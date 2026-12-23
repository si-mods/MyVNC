// SPDX-License-Identifier: GPL-2.0-or-later

package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"log/slog"
	"os"
	"slices"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/si-mods/MyVNC/rfb"
	"github.com/si-mods/MyVNC/viewer"
)

// agent holds the one session the process keeps.
type agent struct {
	readonly bool
	log      *slog.Logger
	enabled  func() error       // nil in tests: on
	known    *viewer.KnownHosts // the window's; nil trusts nothing

	cmu sync.Mutex // serialises connect and disconnect
	mu  sync.Mutex
	cur *conn
}

type none struct{}

func text(s string) (*mcp.CallToolResult, any, error) {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}, nil, nil
}

func jsonText(v any) (*mcp.CallToolResult, any, error) {
	b, err := json.Marshal(v)
	if err != nil {
		return nil, nil, err
	}
	return text(string(b))
}

// session returns the live session or a not_connected error.
func (a *agent) session() (*conn, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.cur == nil:
		return nil, errors.New("not_connected: call connect first")
	case !a.cur.alive():
		return nil, fmt.Errorf("not_connected: the session ended (%v); call connect again", a.cur.err)
	}
	return a.cur, nil
}

// input returns the live session for a tool that sends input, which
// read-only mode forbids.
func (a *agent) input(ctx context.Context, tool string) (*conn, error) {
	if a.readonly {
		return nil, fmt.Errorf("read_only: %s is disabled because MYVNC_MCP_READONLY is set", tool)
	}
	c, err := a.session()
	if err != nil {
		return nil, err
	}
	switch tool {
	case "click", "move", "drag", "scroll", "type_text", "key":
		if c.inputBlocked() {
			return nil, errors.New("input_blocked: " + noInputNote)
		}
	}
	if err := c.waitInput(ctx); err != nil { // never report ok for input the Mac would drop
		return nil, err
	}
	return c, nil
}

const noInputNote = "MyVNC on the Mac has no Accessibility permission; allow it there in System Settings -> Privacy & Security -> Accessibility, then connect again"

func (c *conn) inputBlocked() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.noInput
}

// point checks that x, y is a framebuffer pixel.
func point(c *conn, x, y int) error {
	w, h := c.size()
	if x < 0 || y < 0 || x >= w || y >= h {
		return fmt.Errorf("invalid_argument: (%d,%d) is outside the %dx%d framebuffer", x, y, w, h)
	}
	return nil
}

func newServer(a *agent) *mcp.Server {
	s := mcp.NewServer(&mcp.Implementation{Name: "myvnc-mcp", Version: "1"}, &mcp.ServerOptions{
		Instructions: "Operates a remote desktop (Mac ARD, MyVNC's Mac Companion or VNC). Call connect, then screenshot. " +
			"All coordinates are framebuffer pixels; the screenshot text gives the framebuffer size and the scale.",
	})
	mcp.AddTool(s, &mcp.Tool{Name: "connect", Description: "Connect to a VNC or Mac Screen Sharing (ARD) server, or with protocol mdp to MyVNC's Mac Companion, replacing any current session. " +
		"mdp shows the Mac's own virtual display as decoded video, reads the pairing code from MYVNC_MCP_PAIRING_CODE only, checks the Mac's certificate, and takes the Mac over from any other MDP viewer; the rest of this text is about VNC and ARD. " +
		"The password is read from the environment variable MYVNC_MCP_PASSWORD only. On an ARD server it also asks for a virtual display " +
		"(1920x1080), a separate screen for your pictures, and waits up to 20 s for the Mac to draw it (a warning line says if it has not) and a few seconds more until the Mac accepts input, so connect returns when input works. " +
		"The default virtual display is the recommended mode: virtual_display:false mirrors the main display, which is unreliable on macOS 27 (only the menu bar may update, the desktop stays black). " +
		"Close other viewers of the same Mac first: a second High Performance viewer (such as the MyVNC window) turns this picture black and makes set_display time out. " +
		"Input is NOT isolated: the pointer and keyboard are the Mac's one global pair, shared with anyone using that Mac, and the pointer stays where you left it."}, a.connect)
	mcp.AddTool(s, &mcp.Tool{Name: "disconnect", Description: "Close the current session."}, a.disconnect)
	mcp.AddTool(s, &mcp.Tool{Name: "status", Description: "Connection state: connected, framebuffer size, server name, encryption, security type and age of the last frame."}, a.status)
	mcp.AddTool(s, &mcp.Tool{Name: "screenshot", Description: "Image of the latest frame, served from memory without a round trip. " +
		"scale (0-1, default 0.5) shrinks it; region {x,y,w,h} in framebuffer pixels crops first. The text result gives the framebuffer size, the region and the scale: " +
		"a point (px,py) of the image is framebuffer (region.x+px/scale, region.y+py/scale). A screenshot taken right after input may still show the old screen."}, a.screenshot)
	mcp.AddTool(s, &mcp.Tool{Name: "click", Description: "Click at framebuffer pixel x,y. button: left (default), right or middle. double: click twice." +
		" Acts on the Mac's shared global pointer and keyboard: it moves the real cursor and is shared with anyone at the Mac."}, a.click)
	mcp.AddTool(s, &mcp.Tool{Name: "move", Description: "Move the pointer to framebuffer pixel x,y." +
		" Acts on the Mac's shared global pointer and keyboard: it moves the real cursor and is shared with anyone at the Mac."}, a.move)
	mcp.AddTool(s, &mcp.Tool{Name: "drag", Description: "Press the left button at x1,y1, move to x2,y2 and release (framebuffer pixels)." +
		" Acts on the Mac's shared global pointer and keyboard: it moves the real cursor and is shared with anyone at the Mac."}, a.drag)
	mcp.AddTool(s, &mcp.Tool{Name: "scroll", Description: "Scroll at framebuffer pixel x,y. dy > 0 scrolls down, dy < 0 up; dx > 0 right, dx < 0 left; in wheel clicks (at most 50)." +
		" Acts on the Mac's shared global pointer and keyboard: it moves the real cursor and is shared with anyone at the Mac."}, a.scroll)
	mcp.AddTool(s, &mcp.Tool{Name: "type_text", Description: "Type text as key presses, one key per character; non-ASCII included. Newline is Return, tab is Tab. At most 10000 characters." +
		" Acts on the Mac's shared global pointer and keyboard: it moves the real cursor and is shared with anyone at the Mac."}, a.typeText)
	mcp.AddTool(s, &mcp.Tool{Name: "key", Description: "Press a key or combo, modifiers joined by +: \"Return\", \"ctrl+alt+Delete\", \"cmd+space\", \"shift+Tab\", \"F5\". " +
		"Modifiers: ctrl, alt (Option), shift, cmd (Command, also super/win/meta). Keys: a single character, Return, Escape, Tab, space, BackSpace, Delete, Home, End, PageUp, PageDown, Up, Down, Left, Right, F1-F24; \"plus\" is +." +
		" Acts on the Mac's shared global pointer and keyboard: it moves the real cursor and is shared with anyone at the Mac."}, a.key)
	mcp.AddTool(s, &mcp.Tool{Name: "clipboard_get", Description: "The remote clipboard text. If the server does not send it within 1 s, the last text seen (possibly empty) is returned and marked stale. On mdp it is the last text the Mac sent, stale if none came since connect."}, a.clipboardGet)
	mcp.AddTool(s, &mcp.Tool{Name: "clipboard_set", Description: "Set the remote clipboard text; paste it with key cmd+v or ctrl+v."}, a.clipboardSet)
	mcp.AddTool(s, &mcp.Tool{Name: "upload", Description: "Send a file or folder to the Mac (ARD only). local_path is relative to the one local directory MYVNC_MCP_FILES_DIR (files_disabled if unset); " +
		"remote_dir is an absolute folder on the Mac, default the user's Downloads. A name the Mac already has is stored as \"name 2.ext\"; the result lists the final remote paths. Limited by MYVNC_MCP_MAX_FILE_MB. Disabled in read-only mode."}, a.upload)
	mcp.AddTool(s, &mcp.Tool{Name: "download", Description: "Fetch a file or folder from the Mac (ARD only) into MYVNC_MCP_FILES_DIR (files_disabled if unset). remote_path is absolute on the Mac; local_dir an existing folder inside the files directory. " +
		"An existing local name is never overwritten: the new copy gets \"name (2)\". Limited by MYVNC_MCP_MAX_FILE_MB. Disabled in read-only mode, since it can read any file the Mac user can."}, a.download)
	mcp.AddTool(s, &mcp.Tool{Name: "set_display", Description: "Ask for a desktop of width x height pixels (a Mac virtual display at density 1 or 2 pixels a point, default 1; otherwise a server resize). " +
		"Reports the new framebuffer size, or that the server refused."}, a.setDisplay)
	return s
}

type connectIn struct {
	Host     string `json:"host" jsonschema:"server host name or address"`
	Protocol string `json:"protocol,omitempty" jsonschema:"vnc (default; VNC and Mac Screen Sharing) or mdp (MyVNC's Mac Companion)"`
	Port     int    `json:"port,omitempty" jsonschema:"TCP port, default 5900, or 5910 for mdp"`
	User     string `json:"user,omitempty" jsonschema:"user name; Mac ARD needs one"`
	Security string `json:"security,omitempty" jsonschema:"auto (default), ard, vnc, none or secure (no unencrypted types)"`
	Virtual  *bool  `json:"virtual_display,omitempty" jsonschema:"on ARD, ask for a virtual display; default true; mdp always has one"`
	CertPin  string `json:"cert_sha256,omitempty" jsonschema:"mdp: SHA-256 fingerprint of the Mac's certificate, when it was not trusted in the MyVNC window; confirm it with the user first"`
}

func (a *agent) connect(ctx context.Context, _ *mcp.CallToolRequest, in connectIn) (*mcp.CallToolResult, any, error) {
	if a.enabled != nil && a.enabled() != nil {
		return nil, nil, errors.New("mcp_disabled: " + OffMessage)
	}
	if in.Host == "" {
		return nil, nil, errors.New("invalid_argument: host is required")
	}
	mdp := in.Protocol == "mdp"
	switch {
	case !mdp && in.Protocol != "" && in.Protocol != "vnc":
		return nil, nil, errors.New("invalid_argument: protocol must be vnc or mdp")
	case mdp && (in.User != "" || in.Security != ""):
		return nil, nil, errors.New("invalid_argument: user and security do not apply to mdp")
	case mdp && in.Virtual != nil && !*in.Virtual:
		return nil, nil, errors.New("invalid_argument: mdp always shows a virtual display")
	case !mdp && in.CertPin != "":
		return nil, nil, errors.New("invalid_argument: cert_sha256 is for mdp only")
	}
	if in.Port == 0 {
		in.Port = 5900
		if mdp {
			in.Port = mdpPort
		}
	}
	if in.Port < 1 || in.Port > 65535 {
		return nil, nil, errors.New("invalid_argument: port out of range")
	}
	types, err := secTypes(in.Security)
	if err != nil {
		return nil, nil, err
	}
	a.cmu.Lock()
	defer a.cmu.Unlock()
	a.mu.Lock()
	old := a.cur
	a.cur = nil
	a.mu.Unlock()
	if old != nil {
		old.close()
	}
	addr := viewer.Target{Host: in.Host, Port: in.Port}.Addr()
	var c *conn
	if mdp {
		if c, err = dialMDP(addr, os.Getenv("MYVNC_MCP_PAIRING_CODE"), 1920, 1080, trustCert(a.known, addr, in.CertPin), a.log); err != nil {
			return nil, nil, err
		}
	} else if c, err = dial(addr, in.User, os.Getenv("MYVNC_MCP_PASSWORD"), types, a.log); err != nil {
		return nil, nil, fmt.Errorf("connect_failed: %v", err)
	}
	ok := false
	defer func() {
		if !ok {
			c.close()
		}
	}()
	wait := frameWait
	if mdp {
		wait = layoutWait // the Mac makes its virtual display first
	}
	if err := c.waitFrame(wait); err != nil {
		return nil, nil, err
	}
	note := ""
	if mdp {
		c.settle(time.Time{}) // windows move to the new display
		if c.inputBlocked() {
			note = "\nWARNING: input is blocked: " + noInputNote
		}
	}
	if c.s.SecurityType() == rfb.SecTypeDH && (in.Virtual == nil || *in.Virtual) && !a.readonly {
		_, _, st := c.setDisplay(1920, 1080, 1)
		note = layoutNote(st)
		if err := c.waitInput(ctx); err != nil {
			return nil, nil, err
		}
	}
	ok = true
	a.mu.Lock()
	a.cur = c
	a.mu.Unlock()
	w, h := c.size()
	return text(fmt.Sprintf("connected: %dx%d, %s, encrypted=%v%s", w, h, c.security(), c.s.Encrypted(), note))
}

// security names how the session is secured.
func (c *conn) security() string {
	if c.mdp {
		return c.s.SecurityKind()
	}
	return viewer.SecTypeName(c.s.SecurityType())
}

// layoutNote says how a virtual display request ended.
func layoutNote(st layoutState) string {
	switch st {
	case laid:
		return "; virtual display ready"
	case refusedSize:
		return "; virtual display refused by the server"
	}
	return "\nWARNING: virtual display not laid out yet; screenshots may be blank until the Mac draws it"
}

func (a *agent) disconnect(context.Context, *mcp.CallToolRequest, none) (*mcp.CallToolResult, any, error) {
	a.cmu.Lock()
	defer a.cmu.Unlock()
	a.mu.Lock()
	c := a.cur
	a.cur = nil
	a.mu.Unlock()
	if c == nil {
		return text("not connected")
	}
	c.close()
	return text("disconnected")
}

func (a *agent) status(context.Context, *mcp.CallToolRequest, none) (*mcp.CallToolResult, any, error) {
	a.mu.Lock()
	c := a.cur
	a.mu.Unlock()
	if c == nil {
		return jsonText(map[string]any{"connected": false})
	}
	w, h := c.size()
	c.mu.Lock()
	name := c.name
	c.mu.Unlock()
	c.fm.Lock()
	at := c.at
	c.fm.Unlock()
	st := map[string]any{
		"connected": c.alive(), "width": w, "height": h, "server_name": name,
		"encrypted": c.s.Encrypted(), "security": c.security(),
		"read_only": a.readonly,
	}
	if c.mdp {
		c.do(func(s *viewer.Session) { st["video"] = s.Media })
		st["media_path"] = "tcp"
		if c.s.CompanionUDP() {
			st["media_path"] = "udp"
		}
	}
	if !at.IsZero() {
		st["last_frame_age_ms"] = time.Since(at).Milliseconds()
	}
	if !c.alive() {
		st["error"] = fmt.Sprint(c.err)
	}
	return jsonText(st)
}

type shotIn struct {
	Scale  float64 `json:"scale,omitempty" jsonschema:"0 < scale <= 1, default 0.5"`
	Region *Region `json:"region,omitempty" jsonschema:"framebuffer pixels to crop to first"`
	Format string  `json:"format,omitempty" jsonschema:"jpeg (default, quality 70) or png"`
}

func (a *agent) screenshot(_ context.Context, _ *mcp.CallToolRequest, in shotIn) (*mcp.CallToolResult, any, error) {
	c, err := a.session()
	if err != nil {
		return nil, nil, err
	}
	if in.Scale == 0 {
		in.Scale = 0.5
	}
	if !(in.Scale > 0 && in.Scale <= 1) {
		return nil, nil, errors.New("invalid_argument: scale must be above 0 and at most 1")
	}
	if err := c.waitFrame(1500 * time.Millisecond); err != nil {
		return nil, nil, err
	}
	// A picture that is blank (a Mac lays out a display late) or still
	// being drawn gets shotWait to fill and go quiet before it is returned
	// as it is.
	timeout := time.After(shotWait)
	var img *image.RGBA
	var fw, fh, ow, oh int
	var r image.Rectangle
	var age time.Duration
	for img == nil {
		c.fm.Lock()
		fb := c.snap
		fw, fh = fb.Rect.Dx(), fb.Rect.Dy()
		if r, err = cropRect(fw, fh, in.Region); err != nil {
			c.fm.Unlock()
			return nil, nil, err
		}
		tick := c.tick
		var wake <-chan time.Time
		isBlank, q := blank(fb, r), time.Since(c.at)
		if !isBlank && q < shotQuiet {
			wake = time.After(shotQuiet - q)
		}
		if timeout == nil || !isBlank && wake == nil {
			ow, oh = outSize(r.Dx(), r.Dy(), in.Scale)
			img = scaleRegion(fb, r, ow, oh) // under fm: the read goroutine updates snap in place
			age = time.Since(c.at)
		}
		c.fm.Unlock()
		if img == nil {
			select {
			case <-tick:
			case <-wake:
			case <-timeout:
				timeout = nil
			case <-c.done:
				timeout = nil
			}
		}
	}
	data, mime, err := encodeImage(img, in.Format)
	if err != nil {
		return nil, nil, err
	}
	return &mcp.CallToolResult{Content: []mcp.Content{
		&mcp.ImageContent{Data: data, MIMEType: mime},
		&mcp.TextContent{Text: fmt.Sprintf("framebuffer %dx%d; region x=%d y=%d w=%d h=%d; image %dx%d; scale %.4g (framebuffer = region origin + image pixel / scale); frame age %d ms",
			fw, fh, r.Min.X, r.Min.Y, r.Dx(), r.Dy(), ow, oh, in.Scale, age.Milliseconds())},
	}}, nil, nil
}

type clickIn struct {
	X      int    `json:"x" jsonschema:"framebuffer pixel x"`
	Y      int    `json:"y" jsonschema:"framebuffer pixel y"`
	Button string `json:"button,omitempty" jsonschema:"left (default), right or middle"`
	Double bool   `json:"double,omitempty" jsonschema:"click twice"`
}

// Pointer button masks of Session.Pointer.
const (
	btnLeft   = 1
	btnMiddle = 2
	btnRight  = 4
)

func (a *agent) click(ctx context.Context, _ *mcp.CallToolRequest, in clickIn) (*mcp.CallToolResult, any, error) {
	c, err := a.input(ctx, "click")
	if err != nil {
		return nil, nil, err
	}
	var mask uint16
	switch in.Button {
	case "", "left":
		mask = btnLeft
	case "right":
		mask = btnRight
	case "middle":
		mask = btnMiddle
	default:
		return nil, nil, errors.New("invalid_argument: button must be left, right or middle")
	}
	if err := point(c, in.X, in.Y); err != nil {
		return nil, nil, err
	}
	c.do(func(s *viewer.Session) {
		s.Pointer(0, in.X, in.Y)
		for range 1 + b2i(in.Double) {
			s.Pointer(mask, in.X, in.Y)
			s.Pointer(0, in.X, in.Y)
		}
	})
	return text("ok")
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

type pointIn struct {
	X int `json:"x" jsonschema:"framebuffer pixel x"`
	Y int `json:"y" jsonschema:"framebuffer pixel y"`
}

func (a *agent) move(ctx context.Context, _ *mcp.CallToolRequest, in pointIn) (*mcp.CallToolResult, any, error) {
	c, err := a.input(ctx, "move")
	if err != nil {
		return nil, nil, err
	}
	if err := point(c, in.X, in.Y); err != nil {
		return nil, nil, err
	}
	c.do(func(s *viewer.Session) { s.Pointer(0, in.X, in.Y) })
	return text("ok")
}

type dragIn struct {
	X1 int `json:"x1"`
	Y1 int `json:"y1"`
	X2 int `json:"x2"`
	Y2 int `json:"y2"`
}

// dragSteps is how many moves a drag takes, so that the target sees a path.
const dragSteps = 8

var (
	dragStepDelay = 10 * time.Millisecond
	keyChunkDelay = 5 * time.Millisecond
)

func (a *agent) drag(ctx context.Context, _ *mcp.CallToolRequest, in dragIn) (*mcp.CallToolResult, any, error) {
	c, err := a.input(ctx, "drag")
	if err != nil {
		return nil, nil, err
	}
	if err := errors.Join(point(c, in.X1, in.Y1), point(c, in.X2, in.Y2)); err != nil {
		return nil, nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	c.do(func(s *viewer.Session) {
		s.Pointer(0, in.X1, in.Y1)
		s.Pointer(btnLeft, in.X1, in.Y1)
	})
	lastX, lastY := in.X1, in.Y1
	t := time.NewTimer(dragStepDelay)
	defer t.Stop()
	for i := 1; i <= dragSteps; i++ {
		if i > 1 {
			t.Reset(dragStepDelay)
		}
		select {
		case <-t.C:
		case <-ctx.Done():
			c.do(func(s *viewer.Session) { s.Pointer(0, lastX, lastY) })
			return nil, nil, ctx.Err()
		}
		lastX = in.X1 + (in.X2-in.X1)*i/dragSteps
		lastY = in.Y1 + (in.Y2-in.Y1)*i/dragSteps
		c.do(func(s *viewer.Session) { s.Pointer(btnLeft, lastX, lastY) })
	}
	c.do(func(s *viewer.Session) { s.Pointer(0, in.X2, in.Y2) })
	return text("ok")
}

type scrollIn struct {
	X  int `json:"x" jsonschema:"framebuffer pixel x"`
	Y  int `json:"y" jsonschema:"framebuffer pixel y"`
	DX int `json:"dx,omitempty" jsonschema:"wheel clicks right (positive) or left"`
	DY int `json:"dy,omitempty" jsonschema:"wheel clicks down (positive) or up"`
}

// Wheel bits of Session.Pointer.
const (
	wheelUp    = 8
	wheelDown  = 16
	wheelLeft  = 32
	wheelRight = 64
)

func (a *agent) scroll(ctx context.Context, _ *mcp.CallToolRequest, in scrollIn) (*mcp.CallToolResult, any, error) {
	c, err := a.input(ctx, "scroll")
	if err != nil {
		return nil, nil, err
	}
	if err := point(c, in.X, in.Y); err != nil {
		return nil, nil, err
	}
	if abs(in.DX) > 50 || abs(in.DY) > 50 {
		return nil, nil, errors.New("invalid_argument: dx and dy are at most 50 clicks")
	}
	c.do(func(s *viewer.Session) {
		s.Pointer(0, in.X, in.Y)
		wheel := func(bit uint16, n int) {
			for range n {
				s.Pointer(bit, in.X, in.Y)
				s.Pointer(0, in.X, in.Y)
			}
		}
		switch {
		case in.DY != 0 && s.AppleWheelAvailable():
			s.AppleWheel(float64(-in.DY), in.X, in.Y) // positive lines scroll up
		case in.DY > 0:
			wheel(wheelDown, in.DY)
		case in.DY < 0:
			wheel(wheelUp, -in.DY)
		}
		if in.DX > 0 {
			wheel(wheelRight, in.DX)
		} else if in.DX < 0 {
			wheel(wheelLeft, -in.DX)
		}
	})
	return text("ok")
}

func abs(n int) int { return max(n, -n) }

// sendKeys sends key events in chunks, pausing between them so that the
// session's input queue (1024 messages) cannot overflow on a slow link.
func sendKeys(ctx context.Context, c *conn, ev []keyEvt) error {
	const chunk = 200
	var held []uint32
	for len(ev) > 0 {
		if err := ctx.Err(); err != nil {
			releaseKeys(c, held)
			return err
		}
		n := min(chunk, len(ev))
		c.do(func(s *viewer.Session) {
			for _, e := range ev[:n] {
				s.Key(0, e.sym, e.down)
				if e.down {
					held = append(held, e.sym)
				} else if i := slices.Index(held, e.sym); i >= 0 {
					held = slices.Delete(held, i, i+1)
				}
			}
		})
		ev = ev[n:]
		if len(ev) > 0 {
			t := time.NewTimer(keyChunkDelay)
			select {
			case <-t.C:
			case <-ctx.Done():
				t.Stop()
				releaseKeys(c, held)
				return ctx.Err()
			}
		}
	}
	return nil
}

func releaseKeys(c *conn, held []uint32) {
	if len(held) == 0 {
		return
	}
	c.do(func(s *viewer.Session) {
		for i := len(held) - 1; i >= 0; i-- {
			s.Key(0, held[i], false)
		}
	})
}

type textIn struct {
	Text string `json:"text"`
}

func (a *agent) typeText(ctx context.Context, _ *mcp.CallToolRequest, in textIn) (*mcp.CallToolResult, any, error) {
	c, err := a.input(ctx, "type_text")
	if err != nil {
		return nil, nil, err
	}
	if len([]rune(in.Text)) > 10000 {
		return nil, nil, errors.New("invalid_argument: text is longer than 10000 characters")
	}
	if err := sendKeys(ctx, c, textEvents(in.Text)); err != nil {
		return nil, nil, err
	}
	return text("ok")
}

type keyIn struct {
	Combo string `json:"combo" jsonschema:"for example Return, ctrl+alt+Delete, cmd+space"`
}

func (a *agent) key(ctx context.Context, _ *mcp.CallToolRequest, in keyIn) (*mcp.CallToolResult, any, error) {
	c, err := a.input(ctx, "key")
	if err != nil {
		return nil, nil, err
	}
	ev, err := parseCombo(in.Combo)
	if err != nil {
		return nil, nil, fmt.Errorf("invalid_argument: %v", err)
	}
	if err := sendKeys(ctx, c, ev); err != nil {
		return nil, nil, err
	}
	return text("ok")
}

func (a *agent) clipboardGet(ctx context.Context, _ *mcp.CallToolRequest, _ none) (*mcp.CallToolResult, any, error) {
	c, err := a.session()
	if err != nil {
		return nil, nil, err
	}
	if c.mdp { // the Mac Companion sends each new text by itself
		c.mu.Lock()
		defer c.mu.Unlock()
		return jsonText(map[string]any{"text": c.clip, "stale": !c.clipSet})
	}
	select { // forget a token from an older text
	case <-c.clipCh:
	default:
	}
	c.do(func(s *viewer.Session) { s.RequestClipboard() })
	stale := false
	t := time.NewTimer(time.Second)
	defer t.Stop()
	select {
	case <-c.clipCh:
	case <-t.C:
		stale = true
	case <-c.done:
		return nil, nil, fmt.Errorf("not_connected: the session ended (%v); call connect again", c.err)
	case <-ctx.Done():
		return nil, nil, ctx.Err()
	}
	c.mu.Lock()
	clip := c.clip
	c.mu.Unlock()
	return jsonText(map[string]any{"text": clip, "stale": stale})
}

func (a *agent) clipboardSet(ctx context.Context, _ *mcp.CallToolRequest, in textIn) (*mcp.CallToolResult, any, error) {
	c, err := a.input(ctx, "clipboard_set")
	if err != nil {
		return nil, nil, err
	}
	c.do(func(s *viewer.Session) {
		s.SendClipboard(in.Text)
		if c.mdp {
			c.clip, c.clipSet = in.Text, true // the Mac does not send it back
		}
	})
	return text("ok")
}

type displayIn struct {
	Width   int `json:"width" jsonschema:"pixels, 320 to 8192"`
	Height  int `json:"height" jsonschema:"pixels, 200 to 8192"`
	Density int `json:"density,omitempty" jsonschema:"pixels a point on a Mac, 1 (default) or 2"`
}

func (a *agent) setDisplay(ctx context.Context, _ *mcp.CallToolRequest, in displayIn) (*mcp.CallToolResult, any, error) {
	c, err := a.input(ctx, "set_display")
	if err != nil {
		return nil, nil, err
	}
	if in.Density == 0 {
		in.Density = 1
	}
	if in.Width < 320 || in.Width > 8192 || in.Height < 200 || in.Height > 8192 || in.Density < 1 || in.Density > 2 {
		return nil, nil, errors.New("invalid_argument: width 320-8192, height 200-8192, density 1 or 2")
	}
	w, h, st := c.setDisplay(in.Width, in.Height, in.Density)
	if err := c.waitInput(ctx); err != nil {
		return nil, nil, err
	}
	switch st {
	case laid:
		return text(fmt.Sprintf("framebuffer is now %dx%d", w, h))
	case timedOut:
		return text(fmt.Sprintf("framebuffer is %dx%d; WARNING: the new display is not laid out yet, screenshots may be blank", w, h))
	}
	return nil, nil, fmt.Errorf("display_unchanged: the framebuffer is %dx%d; the server refused or limited the size, or the session ended", w, h)
}
