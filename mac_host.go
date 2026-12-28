// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/egoist/mygo"
	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/companion"
	"github.com/si-mods/MyVNC/locales"
)

const macHostSecretKey = "myvnc:mac-host-token"

const macHostTokenAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

var (
	macHostCodecs = []string{"hevc", "h264"}
	macHostFPSs   = []int{60, 120}
)

type macHostStartReq struct {
	Port             int
	Token            string
	IdentityDir      string
	Codec            string
	FPS              int
	VirtualDisplay   bool
	Audio            bool
	Curtain          bool
	LockOnDisconnect bool
	LidAwake         bool
	AdaptiveFPS      bool
	Log              *slog.Logger
	OnEvent          func(macHostEvent)
}

type macHostReady struct {
	Event           string `json:"event"`
	Port            int    `json:"port"`
	Fingerprint     string `json:"fingerprint"`
	VirtualDisplay  bool   `json:"virtualDisplay"`
	Audio           bool   `json:"audio"`
	Touch           bool   `json:"touch"`
	ScreenRecording bool   `json:"screenRecording"`
	Accessibility   bool   `json:"accessibility"`
	ARDConflict     bool   `json:"ardConflict"`
	LidAwake        bool   `json:"lidAwake"`
	Curtain         bool   `json:"curtain"`
	AdaptiveFPS     bool   `json:"adaptiveFPS"`
}

type macHostEvent struct {
	Event                    string `json:"event"`
	Code                     string `json:"code"`
	ExpiresAt                int64  `json:"expiresAt"`
	RemainingSeconds         int    `json:"remainingSeconds"`
	ActiveCode               string `json:"activeCode"`
	ActiveCodeExpiresAt      int64  `json:"activeCodeExpiresAt"`
	ActiveCodeRemainingSec   int    `json:"activeCodeRemainingSeconds"`
	ConsecutiveFailures      int    `json:"consecutiveFailures"`
	IsInCooldown             bool   `json:"isInCooldown"`
	CooldownRemainingSeconds int    `json:"cooldownRemainingSeconds"`
	IsLockedOut              bool   `json:"isLockedOut"`
	ARDConflict              *bool  `json:"ardConflict,omitempty"`
	LidAwake                 *bool  `json:"lidAwake,omitempty"`
}

type macHostPerms struct {
	ScreenRecording bool
	Accessibility   bool
	Known           bool
}

// macHostHandle represents a running myvnc-host process (real subprocess or test fake).
type macHostHandle interface {
	Ready() macHostReady
	Wait() error
	Stop() error
}

// macHostCommander is optionally implemented by macHostHandle values that
// accept newline-delimited JSON control commands on stdin.
type macHostCommander interface {
	SendCommand(cmd string) error
}

// macHostCtrl owns the bundled macOS Companion Host (`myvnc-host`) lifecycle
// driven from the GUI. All mutating fields are touched on the main UI thread
// via a.post.
type macHostCtrl struct {
	supported      bool
	runner         func(ctx context.Context, req macHostStartReq) (macHostHandle, error)
	checkPerms     func(ctx context.Context) (macHostPerms, error)
	openURL        func(url string)
	installAgent   func(execPath string) error
	uninstallAgent func() error

	handle             macHostHandle
	running            bool
	starting           bool
	retrying           bool            // it ended on its own and starts again soon
	started            macHostSettings // what the start running took
	gen                uint64
	cancel             context.CancelFunc
	done               chan struct{} // closed once the last start has ended
	port               int
	token              string
	fingerprint        string
	virtualDisplay     bool
	audio              bool
	touch              bool
	screenRecording    bool
	accessibility      bool
	permKnown          bool
	checking           bool // Recheck asks macOS for the permissions
	ardConflict        bool
	lidAwakeActive     bool
	adaptiveFPS        bool
	curtain            bool
	oneTimeCode        string
	oneTimeExpiresAt   time.Time
	pairingLockedOut   bool
	pairingCooldownSec int
	pairingAsked       bool // the host was asked for its pairing state and has not answered
	errText            string
	showToken          bool
	regenAsk           bool // the question before a new pairing code
	portIn             portField

	retryUnit time.Duration // wait before the first restart after a crash
	crashes   int           // in a row, each doubles the wait
	readyAt   time.Time
}

// macHostSettings is what a start of the host takes from the settings.
// Changing one while it runs waits for the next start, as a restart cuts
// off whoever is connected.
type macHostSettings struct {
	port, fps                                        int
	codec                                            string
	virtualDisplay, audio, curtain, lockOnDisconnect bool
	lidAwake, adaptiveFPS                            bool
}

func (a *app) macHostSettings() macHostSettings {
	return macHostSettings{
		port:             a.cfg.MacHostPort,
		fps:              a.cfg.EffectiveMacHostFPS(),
		codec:            a.cfg.EffectiveMacHostCodec(),
		virtualDisplay:   a.cfg.MacHostVirtualDisplay,
		audio:            a.cfg.MacHostAudio,
		curtain:          a.cfg.EffectiveMacHostCurtain(),
		lockOnDisconnect: a.cfg.MacHostLockOnDisconnect,
		lidAwake:         a.cfg.MacHostLidAwake,
		adaptiveFPS:      a.cfg.EffectiveMacHostAdaptiveFPS(),
	}
}

// macHostStale says whether the running host has to start again to use the
// settings.
func (a *app) macHostStale() bool {
	return a.mh.running && a.mh.started != a.macHostSettings()
}

const (
	macHostRetryMax = time.Minute
	macHostStable   = time.Minute // a host that ran this long starts over with a short wait
)

func newMacHostCtrl(supported bool, port *int) *macHostCtrl {
	return &macHostCtrl{
		supported:      supported,
		runner:         spawnMacHostProcess,
		checkPerms:     probeMacHostPermissions,
		openURL:        openMacSystemURL,
		installAgent:   installMacHostLaunchAgent,
		uninstallAgent: uninstallMacHostLaunchAgent,
		adaptiveFPS:    true,
		curtain:        true,
		portIn:         portField{setting: port},
		retryUnit:      time.Second,
	}
}

func generateMacHostToken() string {
	const n = 8
	var b strings.Builder
	b.Grow(n)
	maxIdx := big.NewInt(int64(len(macHostTokenAlphabet)))
	for range n {
		idx, err := rand.Int(rand.Reader, maxIdx)
		if err != nil {
			b.WriteByte('A')
			continue
		}
		b.WriteByte(macHostTokenAlphabet[idx.Int64()])
	}
	return b.String()
}

func findMacHostBinary() (string, error) {
	var candidates []string
	if resDir, err := mygo.App.Path(mygo.PathResources); err == nil && resDir != "" {
		candidates = append(candidates, filepath.Join(resDir, "myvnc-host"))
	}
	if exe, err := os.Executable(); err == nil && exe != "" {
		exeDir := filepath.Dir(exe)
		candidates = append(candidates,
			filepath.Join(exeDir, "..", "Resources", "myvnc-host"),
			filepath.Join(exeDir, "myvnc-host"),
		)
	}
	candidates = append(candidates,
		filepath.Join("companion", "macos", ".build", "release", "myvnc-host"),
		filepath.Join("companion", "macos", ".build", "debug", "myvnc-host"),
	)
	for _, p := range candidates {
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return p, nil
		}
	}
	if p, err := exec.LookPath("myvnc-host"); err == nil {
		return p, nil
	}
	return "", errors.New("bundled myvnc-host helper not found")
}

const macHostStopGrace = 3 * time.Second

type realMacHostProcess struct {
	cmd         *exec.Cmd
	stdinMu     sync.Mutex
	stdin       io.WriteCloser
	stdinClosed bool
	ready       macHostReady
	waitDone    chan struct{}
	waitErr     error
	stopGrace   time.Duration

	stopOnce sync.Once
}

func (p *realMacHostProcess) Ready() macHostReady { return p.ready }

func (p *realMacHostProcess) Wait() error {
	<-p.waitDone
	return p.waitErr
}

func (p *realMacHostProcess) closeStdin() {
	p.stdinMu.Lock()
	p.stdinClosed = true
	stdin := p.stdin
	p.stdin = nil
	p.stdinMu.Unlock()
	if stdin != nil {
		_ = stdin.Close()
	}
}

func (p *realMacHostProcess) SendCommand(cmd string) error {
	p.stdinMu.Lock()
	defer p.stdinMu.Unlock()
	if p.stdinClosed || p.stdin == nil {
		return errors.New("mac host stdin closed")
	}
	line, err := json.Marshal(map[string]string{"cmd": cmd})
	if err != nil {
		return err
	}
	line = append(line, '\n')
	_, err = p.stdin.Write(line)
	return err
}

func terminateProcessAndWait(proc *os.Process, waitDone <-chan struct{}, grace time.Duration) {
	select {
	case <-waitDone:
		return
	default:
	}
	if proc != nil {
		terminateMacHostProcess(proc)
	}
	if grace <= 0 {
		grace = macHostStopGrace
	}
	timer := time.NewTimer(grace)
	defer timer.Stop()
	select {
	case <-waitDone:
		return
	case <-timer.C:
	}
	if proc != nil {
		_ = proc.Kill()
	}
	<-waitDone
}

func (p *realMacHostProcess) Stop() error {
	p.stopOnce.Do(func() {
		p.closeStdin()
		terminateProcessAndWait(p.cmd.Process, p.waitDone, p.stopGrace)
	})
	return nil
}

func spawnMacHostProcess(ctx context.Context, req macHostStartReq) (macHostHandle, error) {
	bin, err := findMacHostBinary()
	if err != nil {
		return nil, err
	}
	args := []string{
		"--port", strconv.Itoa(req.Port),
		"--fps", strconv.Itoa(req.FPS),
		"--codec", req.Codec,
		"--json-status",
		"--stdin-eof",
	}
	if req.IdentityDir != "" {
		args = append(args, "--identity-dir", req.IdentityDir)
	}
	if !req.VirtualDisplay {
		args = append(args, "--no-virtual-display")
	}
	if !req.Audio {
		args = append(args, "--no-audio")
	}
	if req.Curtain {
		args = append(args, "--curtain")
	}
	if req.LockOnDisconnect {
		args = append(args, "--lock-on-disconnect")
	}
	if req.LidAwake {
		args = append(args, "--lid-awake")
	}
	if !req.AdaptiveFPS {
		args = append(args, "--no-adaptive-fps")
	}

	cmd := exec.Command(bin, args...)
	cmd.Env = append(os.Environ(), "MYVNC_COMPANION_TOKEN="+req.Token)
	return spawnMacHostCommand(ctx, cmd, req, macHostStopGrace)
}

func spawnMacHostCommand(ctx context.Context, cmd *exec.Cmd, req macHostStartReq, stopGrace time.Duration) (macHostHandle, error) {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}
	var stderrBuf bytes.Buffer
	var stderrMu sync.Mutex
	stderrPipe, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, err
	}

	if err := cmd.Start(); err != nil {
		_ = stdin.Close()
		return nil, err
	}

	// Drain stderr continuously so the child never blocks on a full pipe,
	// and forward lines to the app logger for post-mortem diagnostics.
	go func() {
		sc := bufio.NewScanner(stderrPipe)
		sc.Buffer(make([]byte, 4096), 64*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			stderrMu.Lock()
			if stderrBuf.Len() < 8192 {
				stderrBuf.WriteString(line)
				stderrBuf.WriteByte('\n')
			}
			stderrMu.Unlock()
			if req.Log != nil {
				req.Log.Info("myvnc-host", "msg", line)
			}
		}
	}()

	readyCh := make(chan macHostReady, 1)
	readErrCh := make(chan error, 1)
	go func() {
		sc := bufio.NewScanner(stdout)
		sc.Buffer(make([]byte, 4096), 64*1024)
		sent := false
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || !strings.HasPrefix(line, "{") {
				continue
			}
			if !sent {
				var r macHostReady
				if err := json.Unmarshal([]byte(line), &r); err == nil && r.Event == "ready" {
					sent = true
					readyCh <- r
					continue
				}
			}
			if req.OnEvent != nil {
				var ev macHostEvent
				if err := json.Unmarshal([]byte(line), &ev); err == nil && ev.Event != "" {
					req.OnEvent(ev)
				}
			}
		}
		if !sent {
			if err := sc.Err(); err != nil {
				readErrCh <- err
			} else {
				readErrCh <- io.EOF
			}
		}
	}()

	p := &realMacHostProcess{
		cmd:       cmd,
		stdin:     stdin,
		waitDone:  make(chan struct{}),
		stopGrace: stopGrace,
	}
	go func() {
		p.waitErr = cmd.Wait()
		close(p.waitDone)
	}()

	lastErr := func(fallback error) error {
		stderrMu.Lock()
		msg := strings.TrimSpace(stderrBuf.String())
		stderrMu.Unlock()
		if msg != "" {
			lines := strings.Split(msg, "\n")
			return errors.New(strings.TrimSpace(lines[len(lines)-1]))
		}
		return fallback
	}

	startTimer := time.NewTimer(15 * time.Second)
	defer startTimer.Stop()

	select {
	case r := <-readyCh:
		p.ready = r
		return p, nil
	case err := <-readErrCh:
		p.closeStdin()
		terminateProcessAndWait(cmd.Process, p.waitDone, stopGrace)
		return nil, lastErr(fmt.Errorf("myvnc-host exited before ready: %w", err))
	case <-ctx.Done():
		p.closeStdin()
		terminateProcessAndWait(cmd.Process, p.waitDone, stopGrace)
		return nil, ctx.Err()
	case <-startTimer.C:
		p.closeStdin()
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		<-p.waitDone
		return nil, lastErr(errors.New("timed out waiting for myvnc-host to start"))
	}
}

func probeMacHostPermissions(ctx context.Context) (macHostPerms, error) {
	bin, err := findMacHostBinary()
	if err != nil {
		return macHostPerms{}, err
	}
	pctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(pctx, bin, "--check-permissions").Output()
	if err != nil {
		return macHostPerms{}, err
	}
	var r macHostReady
	if err := json.Unmarshal(bytes.TrimSpace(out), &r); err != nil {
		return macHostPerms{}, err
	}
	return macHostPerms{
		ScreenRecording: r.ScreenRecording,
		Accessibility:   r.Accessibility,
		Known:           true,
	}, nil
}

func openMacSystemURL(u string) {
	_ = exec.Command("open", u).Start()
}

const macHostSecretTimeout = 2 * time.Second

func secretGetWithTimeout(ctx context.Context, store secretStore, key string) ([]byte, error) {
	if store == nil {
		return nil, errors.New("no secret store")
	}
	type res struct {
		b   []byte
		err error
	}
	ch := make(chan res, 1)
	go func() {
		b, err := store.Get(key)
		ch <- res{b, err}
	}()
	timer := time.NewTimer(macHostSecretTimeout)
	defer timer.Stop()
	select {
	case r := <-ch:
		return r.b, r.err
	case <-timer.C:
		return nil, errors.New("secret store timed out")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func secretSetWithTimeout(ctx context.Context, store secretStore, key string, val []byte) error {
	if store == nil {
		return errors.New("no secret store")
	}
	ch := make(chan error, 1)
	go func() {
		ch <- store.Set(key, val)
	}()
	timer := time.NewTimer(macHostSecretTimeout)
	defer timer.Stop()
	select {
	case err := <-ch:
		return err
	case <-timer.C:
		return errors.New("secret store timed out")
	case <-ctx.Done():
		return ctx.Err()
	}
}

func readFallbackToken(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(b))
}

func writeFallbackToken(path, tok string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, []byte(tok+"\n"), 0o600)
}

func (a *app) macHostTokenFallbackPath() string {
	return filepath.Join(a.dir, "companion-tls", "token")
}

// resolveMacHostToken loads or creates the pairing token off the main thread,
// preferring the system Keychain and falling back to a 0600 file only when
// Keychain is locked or unavailable (e.g. headless/SSH sessions).
func (a *app) resolveMacHostToken(ctx context.Context, cached string) string {
	if cached != "" {
		return cached
	}
	if raw, err := secretGetWithTimeout(ctx, a.secrets, macHostSecretKey); err == nil && len(raw) > 0 {
		if c, ok := decodeCredential(raw); ok && c.Pass != "" {
			return c.Pass
		}
	}
	fallbackPath := a.macHostTokenFallbackPath()
	if tok := readFallbackToken(fallbackPath); tok != "" {
		return tok
	}
	tok := generateMacHostToken()
	if err := secretSetWithTimeout(ctx, a.secrets, macHostSecretKey, []byte(tok)); err != nil {
		a.log.Warn("mac host pairing token keychain save failed; using 0600 fallback", "err", err)
		if ferr := writeFallbackToken(fallbackPath, tok); ferr != nil {
			a.log.Warn("mac host pairing token fallback save failed", "err", ferr)
		}
	}
	return tok
}

func (a *app) macHostToken() string {
	if a.mh != nil && a.mh.token != "" {
		return a.mh.token
	}
	return ""
}

func (a *app) ensureMacHostToken() string {
	if tok := a.macHostToken(); tok != "" {
		return tok
	}
	tok := a.resolveMacHostToken(context.Background(), "")
	if a.mh != nil {
		a.mh.token = tok
	}
	return tok
}

func (a *app) regenerateMacHostToken() {
	tok := generateMacHostToken()
	a.mh.token = tok
	fallbackPath := a.macHostTokenFallbackPath()
	store := a.secrets
	go func() {
		if err := secretSetWithTimeout(context.Background(), store, macHostSecretKey, []byte(tok)); err != nil {
			a.log.Warn("mac host pairing token keychain save failed; using 0600 fallback", "err", err)
			_ = writeFallbackToken(fallbackPath, tok)
		} else {
			_ = os.Remove(fallbackPath)
		}
	}()
	a.notify(locales.MacHostTokenUpdated())
	if a.mh.running || a.mh.starting {
		a.startMacHost()
	} else {
		a.bump()
	}
}

func (a *app) macHostDisplayAddr() string {
	port := a.mh.port
	if port <= 0 {
		port = a.cfg.MacHostPort
	}
	if port <= 0 {
		port = companion.DefaultPort
	}
	return fmt.Sprintf("mdp://%s:%d", preferredLANIP(), port)
}

func (a *app) startMacHost() {
	if a.mh == nil || !a.mh.supported {
		return
	}
	a.mh.crashes = 0
	a.launchMacHost()
}

// macHostDied starts the host again after it ended on its own; the Mac would
// stay out of reach until somebody comes to it. Anything the user does with the
// host changes gen and so cancels it.
func (a *app) macHostDied(gen uint64) {
	if !a.cfg.MacHostEnabled {
		return
	}
	if !a.mh.readyAt.IsZero() && time.Since(a.mh.readyAt) >= macHostStable {
		a.mh.crashes = 0
	}
	a.mh.readyAt = time.Time{}
	wait := min(a.mh.retryUnit<<min(a.mh.crashes, 10), macHostRetryMax)
	a.mh.crashes++
	a.mh.retrying = true
	a.log.Warn("mac host ended, starting it again", "in", wait, "crashes", a.mh.crashes)
	time.AfterFunc(wait, func() {
		a.post(func() {
			if a.mh.gen == gen && a.cfg.MacHostEnabled {
				a.launchMacHost()
			}
		})
	})
}

// macHostSettled runs once a start of the host succeeded or failed. An app
// started in the background shows no window, so this is what tells the
// updater that a version just installed works; without it, the next start
// after a crash or a power loss would put the version before back.
func (a *app) macHostSettled() {
	if a.confirmStart != nil {
		a.confirmStart()
	}
}

func (a *app) launchMacHost() {
	a.endMacHost()

	gen := a.mh.gen
	set := a.macHostSettings()
	a.mh.started = set
	a.mh.starting = true
	a.mh.errText = ""
	a.bump()

	cachedTok := a.mh.token
	port := set.port
	if port < 0 || port > 65535 {
		port = companion.DefaultPort
	}
	req := macHostStartReq{
		Port:             port,
		Token:            cachedTok,
		IdentityDir:      filepath.Join(a.dir, "companion-tls"),
		Codec:            set.codec,
		FPS:              set.fps,
		VirtualDisplay:   set.virtualDisplay,
		Audio:            set.audio,
		Curtain:          set.curtain,
		LockOnDisconnect: set.lockOnDisconnect,
		LidAwake:         set.lidAwake,
		AdaptiveFPS:      set.adaptiveFPS,
		Log:              a.log,
		OnEvent: func(ev macHostEvent) {
			a.post(func() { a.handleMacHostEvent(gen, ev) })
		},
	}

	ctx, cancel := context.WithCancel(context.Background())
	ended, done := a.mh.done, make(chan struct{})
	a.mh.cancel = cancel
	a.mh.done = done
	runner := a.mh.runner

	go func() {
		defer close(done)
		// The one before holds the port until it ended.
		if ended != nil {
			<-ended
		}
		tok := a.resolveMacHostToken(ctx, cachedTok)
		if ctx.Err() != nil {
			return
		}
		req.Token = tok
		a.post(func() {
			if a.mh.gen != gen {
				return
			}
			a.mh.token = tok
		})

		a.log.Info("mac host starting", "port", req.Port, "codec", req.Codec, "fps", req.FPS)
		h, err := runner(ctx, req)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			a.log.Warn("mac host failed to start", "err", err)
			a.post(func() {
				if a.mh.gen != gen {
					return
				}
				a.mh.handle = nil
				a.mh.starting = false
				a.mh.running = false
				a.mh.errText = err.Error()
				a.macHostSettled()
				if a.mh.crashes > 0 {
					a.macHostDied(gen) // it ran before: the cause may pass
					return
				}
				a.cfg.MacHostEnabled = false
				a.saveConfig()
			})
			return
		}

		if ctx.Err() != nil {
			_ = h.Stop()
			return
		}
		r := h.Ready()
		a.log.Info("mac host ready", "port", r.Port, "screenRecording", r.ScreenRecording, "accessibility", r.Accessibility, "ardConflict", r.ARDConflict)
		if ctx.Err() == nil {
			a.post(func() {
				if a.mh.gen != gen {
					return
				}
				a.mh.handle = h
				a.mh.port = r.Port
				a.mh.fingerprint = r.Fingerprint
				a.mh.virtualDisplay = r.VirtualDisplay
				a.mh.audio = r.Audio
				a.mh.touch = r.Touch
				a.mh.screenRecording = r.ScreenRecording
				a.mh.accessibility = r.Accessibility
				a.mh.ardConflict = r.ARDConflict
				a.mh.lidAwakeActive = r.LidAwake
				a.mh.permKnown = true
				a.mh.starting = false
				a.mh.running = true
				a.mh.readyAt = time.Now()
				a.mh.errText = ""
				a.macHostSettled()
			})
		}

		waitDone := make(chan error, 1)
		go func() {
			waitDone <- h.Wait()
		}()

		var exitErr error
		select {
		case <-ctx.Done():
			_ = h.Stop()
			<-waitDone
			return
		case exitErr = <-waitDone:
		}

		if ctx.Err() != nil {
			_ = h.Stop()
			return
		}
		a.post(func() {
			if a.mh.gen != gen {
				return
			}
			a.mh.handle = nil
			a.mh.running = false
			a.mh.starting = false
			a.mh.oneTimeCode = ""
			a.mh.oneTimeExpiresAt = time.Time{}
			if exitErr != nil {
				a.mh.errText = exitErr.Error()
			}
			a.macHostDied(gen)
		})
	}()
}

func (a *app) handleMacHostEvent(gen uint64, ev macHostEvent) {
	if a.mh == nil || a.mh.gen != gen {
		return
	}
	switch ev.Event {
	case "one_time_code":
		a.mh.oneTimeCode = ev.Code
		if ev.ExpiresAt > 0 {
			a.mh.oneTimeExpiresAt = time.Unix(ev.ExpiresAt, 0)
		} else {
			a.mh.oneTimeExpiresAt = time.Now().Add(time.Duration(ev.RemainingSeconds) * time.Second)
		}
	case "pairing_status":
		a.mh.pairingAsked = false
		a.mh.pairingLockedOut = ev.IsLockedOut
		a.mh.pairingCooldownSec = ev.CooldownRemainingSeconds
		if ev.ActiveCode != "" {
			a.mh.oneTimeCode = ev.ActiveCode
			if ev.ActiveCodeExpiresAt > 0 {
				a.mh.oneTimeExpiresAt = time.Unix(ev.ActiveCodeExpiresAt, 0)
			}
		} else {
			a.mh.oneTimeCode = ""
			a.mh.oneTimeExpiresAt = time.Time{}
		}
	}
	if ev.ARDConflict != nil {
		a.mh.ardConflict = *ev.ARDConflict
	}
	if ev.LidAwake != nil {
		a.mh.lidAwakeActive = *ev.LidAwake
	}
}

// endMacHost tells the host to end and does not wait for it, which would
// hold the window: mh.done closes once it has.
func (a *app) endMacHost() {
	a.mh.gen++
	cancel := a.mh.cancel
	a.mh.cancel = nil
	a.mh.handle = nil
	a.mh.running = false
	a.mh.starting = false
	a.mh.retrying = false
	a.mh.ardConflict = false
	a.mh.lidAwakeActive = false
	a.mh.oneTimeCode = ""
	a.mh.oneTimeExpiresAt = time.Time{}
	a.mh.pairingLockedOut = false
	a.mh.pairingCooldownSec = 0
	a.mh.pairingAsked = false
	if cancel != nil {
		cancel()
	}
	a.bump()
}

// stopMacHost ends the host and waits until it has, as the app closes.
func (a *app) stopMacHost() {
	if a.mh == nil {
		return
	}
	a.endMacHost()
	if a.mh.done != nil {
		<-a.mh.done
	}
}

// toggleMacHostLaunchAtLogin registers or removes the login item, as the
// switch now says; the switch goes back when that failed.
func (a *app) toggleMacHostLaunchAtLogin() {
	if a.mh == nil {
		return
	}
	on := a.cfg.MacHostLaunchAtLogin
	var err error
	failed := locales.MacHostLaunchAtLoginOffFailed()
	switch {
	case on && a.mh.installAgent != nil:
		err = a.mh.installAgent("")
		failed = locales.MacHostLaunchAtLoginOnFailed()
	case !on && a.mh.uninstallAgent != nil:
		err = a.mh.uninstallAgent()
	}
	if err != nil && !errors.Is(err, errMacHostLaunchAgentUnsupported) {
		a.log.Warn("changing the mac host launch agent failed", "on", on, "err", err)
		a.cfg.MacHostLaunchAtLogin = !on
		a.notifyError(failed)
	}
	a.saveConfig()
}

// sendMacHost sends cmd to the running host, and says failed, unless it is
// "", when that did not work. It returns whether a host runs that takes
// commands.
func (a *app) sendMacHost(cmd, failed string) bool {
	if a.mh == nil || !a.mh.running || a.mh.handle == nil {
		return false
	}
	cmdr, ok := a.mh.handle.(macHostCommander)
	if !ok {
		return false
	}
	go func() {
		if err := cmdr.SendCommand(cmd); err != nil {
			a.log.Warn("mac host command failed", "cmd", cmd, "err", err)
			if failed != "" {
				a.post(func() { a.notifyError(failed) })
			}
		}
	}()
	return true
}

func (a *app) generateOneTimeCode() {
	a.sendMacHost("generate_code", locales.MacHostCodeFailed())
}

func (a *app) resetPairingLockout() {
	a.sendMacHost("reset_lockout", locales.MacHostResetFailed())
}

// watchPairing keeps the pairing state shown on the page being made true:
// it counts a one-time code down and takes it away once it expired, and
// asks the host every 2 seconds, which tells nobody by itself that a code
// was used or that pairing is locked. It asks again only once the host
// answered, so that a stuck one does not fill its pipe.
func (a *app) watchPairing() {
	c := ui.Current()
	expire := func() {
		if a.mh.oneTimeCode != "" && !time.Now().Before(a.mh.oneTimeExpiresAt) {
			a.mh.oneTimeCode, a.mh.oneTimeExpiresAt = "", time.Time{}
		}
	}
	expire()
	var cancel func()
	n := 0
	var tick func()
	tick = func() {
		if a.mh.oneTimeCode != "" {
			expire()
			a.bump()
		}
		if n%2 == 0 && !a.mh.pairingAsked {
			a.mh.pairingAsked = a.sendMacHost("pairing_status", "")
		}
		n++
		cancel = c.After(time.Second, tick)
	}
	cancel = c.After(0, tick)
	ui.OnCleanup(func() { cancel() })
}

// oneTimeLeft is how long the one-time code is still good for, as 1:42.
func (a *app) oneTimeLeft() string {
	left := max(int(math.Ceil(time.Until(a.mh.oneTimeExpiresAt).Seconds())), 0)
	return fmt.Sprintf("%d:%02d", left/60, left%60)
}

func (a *app) copyMacHostOneTimeCode() {
	if a.mh == nil || a.mh.oneTimeCode == "" {
		return
	}
	a.svc.WriteClipboard(a.mh.oneTimeCode)
	a.notify(locales.MacHostTokenCopied())
}

func (a *app) toggleMacHost() {
	a.saveConfig()
	if a.cfg.MacHostEnabled {
		a.startMacHost()
	} else {
		a.mh.errText = ""
		a.endMacHost()
	}
}

// recheckMacHostPermissions asks macOS for the permissions again. The host
// reads them only as it starts, so it starts again when one was granted; as
// that cuts off whoever is connected, it does not otherwise.
func (a *app) recheckMacHostPermissions() {
	if a.mh == nil || a.mh.checkPerms == nil || a.mh.checking {
		return
	}
	a.mh.checking = true
	gen, check := a.mh.gen, a.mh.checkPerms
	go func() {
		perms, err := check(context.Background())
		a.post(func() {
			a.mh.checking = false
			switch {
			case a.mh.gen != gen: // it started again, and read them
			case err != nil || !perms.Known:
				a.log.Warn("mac host permission check failed", "err", err)
				a.notifyError(locales.MacHostPermCheckFailed())
			case perms.ScreenRecording && !a.mh.screenRecording, perms.Accessibility && !a.mh.accessibility:
				a.startMacHost()
			default:
				var missing []string
				if !perms.ScreenRecording {
					missing = append(missing, locales.MacHostPermScreenRecording())
				}
				if !perms.Accessibility {
					missing = append(missing, locales.MacHostPermAccessibility())
				}
				a.notifyAction(locales.MacHostPermStillMissing(strings.Join(missing, " · ")), locales.RestartNow(), a.startMacHost)
			}
		})
	}()
}

func (a *app) copyMacHostAddress() {
	a.svc.WriteClipboard(a.macHostDisplayAddr())
	a.notify(locales.MacHostAddressCopied())
}

func (a *app) copyMacHostToken() {
	a.svc.WriteClipboard(a.ensureMacHostToken())
	a.notify(locales.MacHostTokenCopied())
}

func (a *app) copyMacHostFingerprint() {
	if a.mh.fingerprint == "" {
		return
	}
	a.svc.WriteClipboard(a.mh.fingerprint)
	a.notify(locales.MacHostFingerprintCopied())
}

func macHostCodecName(codec string) string {
	switch codec {
	case "h264":
		return locales.ArdCodecH264()
	default:
		return locales.ArdCodecHEVC()
	}
}

func shortFingerprint(fp string) string {
	if len(fp) <= 23 {
		return fp
	}
	return fp[:23] + "…"
}

func (a *app) macHostView(k *colors) {
	settingNote(k, locales.MacHostHelp())

	// Live status card with copy actions when running, or error notice if startup failed.
	keyed(a, func() string {
		a.rev.Get()
		switch {
		case a.mh.retrying:
			return "retry:" + a.mh.errText
		case a.mh.errText != "":
			return "err:" + a.mh.errText
		case a.mh.running:
			return fmt.Sprintf("run:%s:%s:%v", a.macHostDisplayAddr(), a.mh.fingerprint, a.macHostStale())
		case a.mh.starting:
			return "starting"
		default:
			return "stopped"
		}
	}, func(_ string) {
		switch {
		case a.mh.retrying:
			calmNoticeCard(toneWarn, "sync", locales.MacHostRetryingTitle(), a.mh.errText,
				noticeAction{Label: locales.RestartNow(), OnClick: a.on(a.startMacHost)})
		case a.mh.errText != "":
			calmNoticeCard(toneDanger, "circle-alert", locales.MacHostErrorTitle(), a.mh.errText)
		case a.mh.running:
			detail := locales.MacHostRunningDetail(a.macHostDisplayAddr())
			if a.mh.fingerprint != "" {
				detail += " · " + shortFingerprint(a.mh.fingerprint)
			}
			actions := []noticeAction{
				{Label: locales.MacHostCopyAddress(), Primary: true, OnClick: a.on(a.copyMacHostAddress)},
				{Label: locales.MacHostCopyToken(), OnClick: a.on(a.copyMacHostToken)},
			}
			if a.mh.fingerprint != "" {
				actions = append(actions, noticeAction{Label: locales.MacHostCopyFingerprint(), OnClick: a.on(a.copyMacHostFingerprint)})
			}
			if a.macHostStale() {
				detail += "\n" + locales.MacHostRestartDetail()
				actions = append(actions, noticeAction{Label: locales.RestartNow(), OnClick: a.on(a.startMacHost)})
			}
			calmNoticeCard(toneGood, "screen-share", locales.MacHostRunningTitle(), detail, actions...)
		case a.mh.starting:
			settingsSummaryCard("screen-share", locales.MacHostStarting(), locales.MacHostStartingDetail(), false)
		default:
			settingsSummaryCard("screen-share", locales.MacHostStoppedTitle(), locales.MacHostStoppedDetail(), false)
		}
	})

	// ARD High Performance conflict warning badge when detected by the host.
	a.show(func() bool { return a.mh.running && a.mh.ardConflict }, func() {
		calmNoticeCard(toneWarn, "circle-alert", locales.MacHostArdConflictTitle(), locales.MdpArdConflictNotice())
	})

	// Guided permission checklist showing Screen Recording & Accessibility status.
	keyed(a, func() string {
		a.rev.Get()
		if !a.mh.running || !a.mh.permKnown {
			return "hidden"
		}
		return fmt.Sprintf("sr=%v:ax=%v", a.mh.screenRecording, a.mh.accessibility)
	}, func(state string) {
		if state == "hidden" {
			return
		}
		permChecklist := func() {
			card(ui.Column().Style(s.Gap(6), s.Padding(10, 14)), k).Children(func() {
				permRow := func(label string, granted bool) {
					ui.Row().Style(s.Gap(8), s.Align(s.Center)).Children(func() {
						ui.Text(label).Style(s.FontSize(scaled(13)), s.FontWeight(600), s.TextColor(k.text), s.Grow(1), s.MinWidth(0))
						if granted {
							pillBadge("check", locales.MacHostPermGranted(), toneGood)
						} else {
							pillBadge("circle-alert", locales.MacHostPermMissing(), toneWarn)
						}
					})
				}
				permRow(locales.MacHostPermScreenRecording(), a.mh.screenRecording)
				permRow(locales.MacHostPermAccessibility(), a.mh.accessibility)
			})
		}
		if a.mh.screenRecording && a.mh.accessibility {
			settingsSummaryCard("shield", locales.MacHostPermissionsReady(),
				locales.MacHostPermScreenRecording()+" · "+locales.MacHostPermAccessibility(), true)
			permChecklist()
			return
		}
		var actions []noticeAction
		if !a.mh.screenRecording {
			actions = append(actions, noticeAction{
				Label:   locales.MacHostOpenScreenRecording(),
				Primary: true,
				OnClick: a.on(func() {
					if a.mh.openURL != nil {
						a.mh.openURL("x-apple.systempreferences:com.apple.preference.security?Privacy_ScreenCapture")
					}
				}),
			})
		}
		if !a.mh.accessibility {
			actions = append(actions, noticeAction{
				Label:   locales.MacHostOpenAccessibility(),
				Primary: a.mh.screenRecording,
				OnClick: a.on(func() {
					if a.mh.openURL != nil {
						a.mh.openURL("x-apple.systempreferences:com.apple.preference.security?Privacy_Accessibility")
					}
				}),
			})
		}
		actions = append(actions, noticeAction{
			Label:    locales.MacHostRecheckPermissions(),
			OnClick:  a.on(a.recheckMacHostPermissions),
			Disabled: a.is(func() bool { return a.mh.checking }),
		})
		calmNoticeCard(toneWarn, "shield", locales.MacHostPermissionsTitle(), locales.MacHostPermissionsDetail(), actions...)
		permChecklist()
	})

	a.settingSwitch(k, locales.MacHostEnable(), locales.MacHostEnableHint(), &a.cfg.MacHostEnabled, a.toggleMacHost)

	// 6-digit One-Time Pairing Code & lockout recovery card.
	a.watchPairing()
	card(ui.Column().Style(s.Gap(10), s.Padding(11, 14)), k).Children(func() {
		ui.Row().Style(s.Wrap(true), s.GapX(16), s.GapY(8), s.Align(s.Center)).Children(func() {
			ui.Column().Style(s.Width(0), s.Grow(1), s.MinWidth(labelMinW), s.Gap(2)).Children(func() {
				ui.Text(locales.MacHostOneTimeCode()).Style(s.FontSize(scaled(13.5)), s.FontWeight(600), s.TextColor(k.text))
				ui.Text(locales.MacHostOneTimeCodeHint()).Style(s.FontSize(scaled(12)), s.TextColor(k.textFaint), s.LineHeight(1.3))
			})
			ui.Button(locales.MacHostGenerateCode()).
				Disabled(a.is(func() bool { return !a.mh.running })).
				OnClick(a.on(a.generateOneTimeCode))
		})
		a.show(func() bool { return a.mh.oneTimeCode != "" }, func() {
			ui.Row().Style(s.Gap(12), s.Align(s.Center), s.Padding(8, 12), s.Radius(10), s.Background(k.hover.Alpha(0.45))).Children(func() {
				ui.Column().Style(s.Grow(1), s.MinWidth(0), s.Gap(2)).Children(func() {
					ui.Text(a.str(func() string { return a.mh.oneTimeCode })).
						Style(s.FontSize(scaled(22)), s.FontWeight(700), s.TextColor(k.text), s.SingleLine(true))
					ui.Text(a.str(func() string { return locales.MacHostCodeExpires(a.oneTimeLeft()) })).
						Style(s.FontSize(scaled(11.5)), s.TextColor(k.textMuted), s.SingleLine(true), s.FontFeatures("tnum"))
				})
				ui.Button(locales.Copy()).OnClick(a.on(a.copyMacHostOneTimeCode))
			})
		})
		a.show(func() bool { return a.mh.pairingLockedOut }, func() {
			calmNoticeCard(
				toneDanger,
				"lock",
				locales.MacHostPairingLockedTitle(),
				locales.MacHostPairingLockedDetail(),
				noticeAction{Label: locales.MacHostResetLockout(), Primary: true, OnClick: a.on(a.resetPairingLockout)},
			)
		})
	})

	settingRow(k, locales.MacHostToken(), locales.MacHostTokenHint(), func() {
		ui.Text(a.str(func() string {
			tok := a.macHostToken()
			if tok == "" {
				return "—"
			}
			if a.mh.showToken {
				return tok
			}
			return "••••••••"
		})).Style(s.FontSize(scaled(13)), s.FontWeight(600), s.TextColor(k.text), s.SingleLine(true))
		ui.Button(a.str(func() string {
			if a.mh.showToken {
				return locales.Hide()
			}
			return locales.Show()
		})).OnClick(a.on(func() {
			a.ensureMacHostToken()
			a.mh.showToken = !a.mh.showToken
		}))
		ui.Button(locales.Copy()).OnClick(a.on(a.copyMacHostToken))
		ui.Button(locales.HiddenDesktopRegenerate()).OnClick(a.on(func() { a.mh.regenAsk = true }))
	})
	ui.AlertDialog(a.dialogOpen(&a.mh.regenAsk, nil), locales.MacHostRegenerateTitle(),
		a.str(func() string { return locales.MacHostRegenerateMessage(yesNo(a.mh.running || a.mh.starting)) }),
		ui.AlertButton{Label: locales.Cancel()},
		ui.AlertButton{Label: locales.HiddenDesktopRegenerate(), Destructive: true, OnClick: a.on(a.regenerateMacHostToken)})

	a.settingSwitch(k, locales.MacHostLaunchAtLogin(), locales.MacHostLaunchAtLoginHint(), &a.cfg.MacHostLaunchAtLogin, a.toggleMacHostLaunchAtLogin)
	a.settingSwitch(k, locales.MacHostLidAwake(), nextStart(locales.MacHostLidAwakeHint()), &a.cfg.MacHostLidAwake, a.saveConfig)
	a.settingSwitch(k, locales.MacHostCurtain(), nextStart(locales.MacHostCurtainHint()), &a.mh.curtain, func() {
		v := a.mh.curtain
		a.cfg.MacHostCurtain = &v
		a.saveConfig()
	})
	a.settingSwitch(k, locales.MacHostLockOnDisconnect(), nextStart(locales.MacHostLockOnDisconnectHint()), &a.cfg.MacHostLockOnDisconnect, a.saveConfig)
	a.settingSwitch(k, locales.MacHostAdaptiveFPS(), nextStart(locales.MacHostAdaptiveFPSHint()), &a.mh.adaptiveFPS, func() {
		v := a.mh.adaptiveFPS
		a.cfg.MacHostAdaptiveFPS = &v
		a.saveConfig()
	})

	settingRow(k, locales.MacHostCodec(), locales.AppliesNextStart(), func() {
		selectOf(a, &a.cfg.MacHostCodec, macHostCodecs, macHostCodecName, a.saveConfig).Label(locales.MacHostCodec())
	})

	settingRow(k, locales.MacHostFPS(), locales.AppliesNextStart(), func() {
		selectOf(a, &a.cfg.MacHostFPS, macHostFPSs, companionFPSName, a.saveConfig).Label(locales.MacHostFPS())
	})

	a.settingSwitch(k, locales.MacHostVirtualDisplay(), nextStart(locales.MacHostVirtualDisplayHint()), &a.cfg.MacHostVirtualDisplay, a.saveConfig)

	a.settingSwitch(k, locales.MacHostAudio(), nextStart(locales.MacHostAudioHint()), &a.cfg.MacHostAudio, a.saveConfig)

	a.portRow(k, locales.MacHostPort(), nextStart(locales.MacHostPortHint()), &a.mh.portIn)
}
