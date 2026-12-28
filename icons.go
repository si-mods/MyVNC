// The app's icons: Kubai Icons' line style (MIT, see
// LICENSES/kubai-icons-MIT.txt), under the names the library gives them.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"sync"
	"time"

	s "github.com/egoist/mygo/style"
	"github.com/egoist/mygo/ui"
	"github.com/kubai087/kubai-icons/packages/mygo/line"
)

// lineIcons are the icons the app shows. The linker leaves out those not
// named here.
var lineIcons = map[string]func() *line.Icon{
	"activity":        line.Activity,
	"app-window":      line.AppWindow,
	"bot":             line.Bot,
	"check":           line.Check,
	"chevron-left":    line.ChevronLeft,
	"chevron-right":   line.ChevronRight,
	"circle-alert":    line.CircleAlert,
	"clipboard":       line.Clipboard,
	"clipboard-paste": line.ClipboardPaste,
	"copy":            line.Copy,
	"download":        line.Download,
	"eye":             line.Eye,
	"file-input":      line.FileInput,
	"file-output":     line.FileOutput,
	"info":            line.Info,
	"key-round":       line.KeyRound,
	"keyboard":        line.Keyboard,
	"lock":            line.Lock,
	"lock-open":       line.LockOpen,
	"maximize":        line.Maximize,
	"minimize":        line.Minimize,
	"minus":           line.Minus,
	"monitor":         line.Monitor,
	"monitor-play":    line.MonitorPlay,
	"more-horizontal": line.MoreHorizontal,
	"plug":            line.Plug,
	"plus":            line.Plus,
	"power":           line.Power,
	"rotate-ccw":      line.RotateCcw,
	"search":          line.Search,
	"settings":        line.Settings,
	"shield-check":    line.ShieldCheck,
	"sliders":         line.Sliders,
	"square":          line.Square,
	"sync":            line.Sync,
	"unplug":          line.Unplug,
	"upload":          line.Upload,
	"wifi-off":        line.WifiOff,
	"x":               line.X,
}

var (
	svgMu sync.RWMutex
	svgs  = map[string]*ui.SVG{}
)

// lineIcon returns the icon name, as "settings".
func lineIcon(name string) *line.Icon {
	f := lineIcons[name]
	if f == nil {
		panic("no icon " + name)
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

// movingIcon shows the icon name in color, playing its motion as the
// pointer comes over the control around it, which hover follows.
func movingIcon(name string, size float32, color s.Color, hover *ui.Signal[bool]) ui.Element {
	return lineIcon(name).View(line.Options{Size: size, Color: color, Hovered: hover.Get, Still: true})
}

// mutedOpacity makes an icon in the text's color as light as iconMuted. A
// moving icon keeps one color, so it fades where a still one changes color.
const mutedOpacity = 0.55

// mutedIcon is the look of a moving icon in the text's color that is muted
// until the group around it is hovered, pressed or focused.
func mutedIcon() s.Attr {
	full := s.Opacity(1)
	return s.Of(s.Opacity(mutedOpacity), s.GroupHover(full), s.GroupPressed(full), s.GroupFocusWithin(full), opacityAnim(130))
}

// opacityAnim fades an element's opacity over ms milliseconds.
func opacityAnim(ms time.Duration) s.Attr {
	return ui.Animate(&ui.Transition{Opacity: true, Animation: ui.Animation{Duration: ms * time.Millisecond, Ease: ui.EaseOut}})
}
