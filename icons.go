// The app's icons: Kubai Icons' line and duotone styles (MIT, see
// LICENSES/kubai-icons-MIT.txt), under the names the library gives them.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"sync"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/kubai087/kubai-icons/packages/mygo/duotone"
	"github.com/kubai087/kubai-icons/packages/mygo/line"
)

// iconArt is an icon's drawings: line for the bare glyphs, as those of the
// title bar's buttons, and duo, in the icon's own color, for the icons that
// stand for something, as a settings page. An icon used as only one of them
// has only that one.
type iconArt struct {
	line  func() *line.Icon
	duo   func() *duotone.Icon
	color iconColor
}

// icons are the icons the app shows. The linker leaves out those not named
// here.
var icons = map[string]iconArt{
	"activity":        {line: line.Activity},
	"app-window":      {duo: duotone.AppWindow, color: inkCyan},
	"bot":             {duo: duotone.Bot, color: inkPink},
	"check":           {line: line.Check},
	"chevron-right":   {line: line.ChevronRight},
	"circle-alert":    {duo: duotone.CircleAlert, color: inkRed},
	"clipboard":       {duo: duotone.Clipboard, color: inkOrange},
	"clipboard-paste": {duo: duotone.ClipboardPaste, color: inkOrange},
	"copy":            {line: line.Copy},
	"download":        {duo: duotone.Download, color: inkBlue},
	"eye":             {line: line.Eye, duo: duotone.Eye, color: inkSlate},
	"eye-off":         {duo: duotone.EyeOff, color: inkGrape},
	"file-down":       {duo: duotone.FileDown, color: inkOrange},
	"file-up":         {duo: duotone.FileUp, color: inkOrange},
	"info":            {duo: duotone.Info, color: inkBlue},
	"key-round":       {duo: duotone.KeyRound, color: inkYellow},
	"keyboard":        {duo: duotone.Keyboard, color: inkSlate},
	"lock":            {duo: duotone.Lock, color: inkYellow},
	"lock-open":       {duo: duotone.LockOpen, color: inkRed},
	"maximize":        {line: line.Maximize},
	"minimize":        {line: line.Minimize},
	"minus":           {line: line.Minus},
	"monitor":         {duo: duotone.Monitor, color: inkBlue},
	"monitor-play":    {duo: duotone.MonitorPlay, color: inkBlue},
	"more-horizontal": {line: line.MoreHorizontal},
	"plug":            {duo: duotone.Plug, color: inkGreen},
	"plus":            {line: line.Plus},
	"power":           {line: line.Power, duo: duotone.Power, color: inkRed},
	"rotate-ccw":      {duo: duotone.RotateCcw, color: inkTeal},
	"screen-share":    {duo: duotone.ScreenShare, color: inkGrape},
	"search":          {duo: duotone.Search, color: inkBlue},
	"settings":        {line: line.Settings, duo: duotone.Settings, color: inkSlate},
	"shield":          {duo: duotone.Shield, color: inkGreen},
	"sliders":         {duo: duotone.Sliders, color: inkPurple},
	"square":          {line: line.Square},
	"sync":            {duo: duotone.Sync, color: inkTeal},
	"unplug":          {line: line.Unplug},
	"upload":          {duo: duotone.Upload, color: inkBlue},
	"wifi-off":        {duo: duotone.WifiOff, color: inkSlate},
	"x":               {line: line.X},
}

// iconColor is what a duotone icon is drawn in: ink its strokes and small
// details, body its large shape.
type iconColor struct{ ink, body s.Color }

// The icons' own colors, by what they stand for: a body as bright as the app
// icon's, and details deeper than it in a light window, lighter in a dark one.
var (
	inkPurple = vivid("#5a2fd6", "#b594ff", "#d9caff", "#7a4df0") // the interface
	inkBlue   = vivid("#1549c4", "#6cabff", "#c4dfff", "#2f74e8") // computers, video and files
	inkOrange = vivid("#a03a00", "#ff9f45", "#ffdfb5", "#cf5f0c") // the clipboard and TigerVNC's files
	inkSlate  = vivid("#34467e", "#93a8e0", "#d5dffa", "#566fb5") // input
	inkGreen  = vivid("#0a642a", "#4fd273", "#c4fad0", "#178a40") // the connection
	inkYellow = vivid("#7a4a00", "#ffc933", "#ffeeae", "#a87200") // credentials
	inkCyan   = vivid("#07588f", "#36c2f5", "#bdeeff", "#0a7fb5") // windows
	inkGrape  = vivid("#8614ab", "#e88bff", "#f8d6ff", "#a934cc") // what this computer shares
	inkPink   = vivid("#ab0f4a", "#ff85b0", "#ffd6e4", "#d43670") // the agent
	inkTeal   = vivid("#005c63", "#2fd0cf", "#b8f7f3", "#0b8287") // updates and other retries
	inkRed    = vivid("#b01022", "#ff8a8f", "#ffd2d4", "#cf3841") // what went wrong
)

// vivid is a duotone icon's ink and body in a light window, and in a dark one.
func vivid(ink, body, darkInk, darkBody string) iconColor {
	return iconColor{ink: pair(s.Hex(ink), s.Hex(darkInk)), body: pair(s.Hex(body), s.Hex(darkBody))}
}

// iconColorOf is the color of a duotone icon by its ink in a light window
// and in a dark one.
func iconColorOf(light, dark s.Color) iconColor {
	return iconColor{ink: pair(light, dark), body: pair(iconBody(light, false), iconBody(dark, true))}
}

// iconBody is the body under ink: paler on light cards and deeper on dark
// ones, where a paler one would swallow the details, as a keyhole.
func iconBody(ink s.Color, dark bool) s.Color {
	if dark {
		return ink.Mix(s.Hex("#000000"), 0.42)
	}
	return ink.Mix(s.Hex("#ffffff"), 0.6)
}

var (
	svgMu sync.RWMutex
	svgs  = map[string]*ui.SVG{}
)

// lineIcon returns the line drawing of the icon name, as "settings".
func lineIcon(name string) *line.Icon {
	f := icons[name].line
	if f == nil {
		panic("no line icon " + name)
	}
	return f()
}

// icon returns the icon name at rest, for ui.Icon to draw in the text's
// color.
func icon(name string) *ui.SVG {
	svgMu.RLock()
	if s, ok := svgs[name]; ok {
		svgMu.RUnlock()
		return s
	}
	svgMu.RUnlock()

	s := lineIcon(name).SVG(line.Options{}, false)

	svgMu.Lock()
	svgs[name] = s
	svgMu.Unlock()
	return s
}

// hoverOf follows the pointer over control, for the icons in it to move
// with. It takes the place of the control's OnHover.
func hoverOf(control ui.Element) *ui.Signal[bool] {
	hover := ui.NewSignal(false)
	control.OnHover(hover.Set)
	return hover
}

// movingIcon shows the line icon name in color, playing its motion as the
// pointer comes over the control around it, which hover follows.
func movingIcon(name string, size float32, color s.Color, hover *ui.Signal[bool]) ui.Element {
	return lineIcon(name).View(line.Options{Size: size, Color: color, Hovered: hover.Get, Still: true})
}

// contentIcon shows the icon name in its own color. It plays its motion as
// the pointer comes over the control around it, which hover follows, and
// stays still without one (nil). A bare glyph, as "plus", is a line in the
// text's color.
func contentIcon(name string, size float32, hover *ui.Signal[bool]) ui.Element {
	art := icons[name]
	if art.duo == nil {
		art.color.ink = colorsOf().text
	}
	return drawIcon(name, size, art.color, hover)
}

// toneIcon shows the icon name, still, in the color of the card or badge of
// tone around it, which says more than its own.
func toneIcon(name string, size float32, tone badgeTone) ui.Element {
	return drawIcon(name, size, toneInks[tone], nil)
}

// toneInks are the colors of toneIcon, by tone.
var toneInks = func() (out [toneDanger + 1]iconColor) {
	for tone := range out {
		out[tone] = iconColorOf(tonePalette(false, badgeTone(tone)).fg, tonePalette(true, badgeTone(tone)).fg)
	}
	return out
}()

// drawIcon shows the icon name in color, as a line when it has no duotone
// drawing.
func drawIcon(name string, size float32, color iconColor, hover *ui.Signal[bool]) ui.Element {
	var hovered func() bool
	if hover != nil {
		hovered = hover.Get
	}
	if duo := icons[name].duo; duo != nil {
		return duo().View(duotone.Options{Size: size, Color: color.ink, Light: color.body, Hovered: hovered, Still: true})
	}
	return lineIcon(name).View(line.Options{Size: size, Color: color.ink, Hovered: hovered, Still: true})
}

// mutedOpacity makes an icon in the text's color as light as iconMuted. A
// moving icon keeps one color, so it fades where a still one changes color.
const mutedOpacity = 0.55

// mutedIcon is the look of a moving icon in the text's color that is muted
// until the group around it is hovered, pressed or focused.
func mutedIcon() s.Attr {
	full := s.Opacity(1)
	return s.Of(s.Opacity(mutedOpacity), s.GroupHover(full), s.GroupPressed(full), s.GroupFocusWithin(full), opacityAnim())
}
