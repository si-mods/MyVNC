// Pure-Go cross-platform RDP connection orchestration and MyGo UI keyboard
// translation for non-Windows platforms.
// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"crypto/x509"
	"math"
	"net"
	"runtime"
	"time"

	"github.com/egoist/mygo/ui"
	"github.com/si-mods/MyVNC/locales"
	"github.com/si-mods/MyVNC/rdp"
	"github.com/si-mods/MyVNC/viewer"
	"github.com/si-mods/MyVNC/viewer/keymap"
)

// useNativeRDP reports whether this platform uses the embedded Windows
// mstscax ActiveX control instead of the pure-Go RDP stack.
func (a *app) useNativeRDP() bool {
	return (runtime.GOOS == "windows" || a.newRDP != nil) && !a.forcePureRDP
}

// connectPureRDP connects t to an RDP server using the pure-Go protocol stack,
// producing a standard viewer.Session rendered on MyVNC's canvas.
func (a *app) connectPureRDP(t *tab, target viewer.Target, server string, again bool) {
	a.disconnectRDP(t)
	addr := target.Addr()
	if !again {
		a.cfg.AddServer(server)
		a.cfg.Username = a.user
		a.saveConfig()
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.connecting, t.since, t.cancel = true, time.Now(), cancel
	t.stage, t.step, t.target = stageConnect, locales.StepConnecting, server
	if !again {
		t.errText = ""
		t.errKind = errKindNone
	}

	cfg, user, pass := a.cfg, "", t.pass
	if t.user != "" {
		user = t.user
	} else if c, ok := cfg.Computers[server]; ok {
		user = c.Username
	} else {
		user = a.user
	}

	comp := cfg.Computers[server]
	t.rdpFixW, t.rdpFixH, t.rdpScale = int32(comp.Width), int32(comp.Height), int32(comp.Scale)
	t.rdpLocal = comp.LocalScale

	scale := int(t.rdpScale)
	if scale <= 0 {
		px := a.pxScale
		if px <= 0 {
			px = 1
		}
		scale = max(100, int(math.Round(float64(px)*100)))
	}
	w, h := int(t.rdpFixW), int(t.rdpFixH)
	if w <= 0 || h <= 0 {
		if a.screenRect.W > 0 && a.screenRect.H > 0 {
			px := a.pxScale
			if px <= 0 {
				px = 1
			}
			w = int(math.Round(float64(a.screenRect.W * px)))
			h = int(math.Round(float64(a.screenRect.H * px)))
		} else {
			w, h = 1280, 800
		}
	}
	if t.rdpLocal {
		lw, lh := localDesktop(int32(w), int32(h), int32(scale))
		w, h = int(lw), int(lh)
		scale = 100
	}
	w, h = rdp.UsableSize(w, h)

	dialFn, rejected := a.rdpDial, t.authRejected
	lg := a.log.With("addr", addr, "proto", "rdp-pure")
	lg.Info("connecting", "server", server, "reconnect", again, "width", w, "height", h, "scale", scale)

	go func() {
		defer cancel()
		var used, usedUser string
		var fromStore bool
		useStore := cfg.Remember && !rejected // as in runRFB

		if pass == "" && useStore {
			if c, ok := a.loadCredential(addr, credAccount); ok {
				if c.User != "" {
					user = c.User
				}
				pass, fromStore = c.Pass, c.Pass != ""
			}
		}
		used, usedUser = pass, user

		promptCreds := func() (string, string, error) {
			msg := ""
			if user == "" {
				msg = locales.AuthNeedsAccount()
			} else if rejected {
				msg = locales.AuthRejected()
			}
			r, err := ask(a, ctx, func() {
				t.authUserNeeded = true
				t.authOpen, t.authUser, t.authPass, t.authMsg = true, user, "", msg
			}, &t.authReply)
			if err != nil {
				return "", "", err
			}
			if !r.ok {
				return "", "", errAuthCanceled
			}
			user, pass, fromStore = r.user, r.pass, false
			used, usedUser = pass, user
			return user, pass, nil
		}

		opt := rdp.Options{
			Host:               target.Host,
			Username:           user,
			Password:           pass,
			PasswordFunc:       promptCreds,
			ClientName:         appName,
			DesktopWidth:       w,
			DesktopHeight:      h,
			DesktopScaleFactor: scale,
			Clipboard:          cfg.AcceptClipboard || cfg.SendClipboard,
			Logger:             lg,
			DialContext:        dialFn,
			VerifyCertificate: func(certs []*x509.Certificate, verr error) error {
				return a.verifyCert(ctx, t, addr, certs[0], verr)
			},
			OnPhase: func(phase string) {
				a.post(func() {
					if !t.connecting {
						return
					}
					if phase == "authenticating" {
						t.stage = stageAuthenticate
						t.step = locales.StepAuthenticating
					} else {
						t.stage = stageConnect
						t.step = locales.StepConnecting
					}
				})
			},
		}

		s, err := viewer.ConnectRDP(ctx, addr, opt, a.post)
		if err != nil {
			if fromStore && rdp.IsCredentialProblem(err) {
				// Stored password was rejected: prompt once and retry.
				rejected = true
				if _, _, perr := promptCreds(); perr == nil {
					opt.Username, opt.Password = user, pass
					s, err = viewer.ConnectRDP(ctx, addr, opt, a.post)
				} else {
					err = perr
				}
			}
		}
		if s != nil {
			s.SetFramePoster(a.framePost(), a.bump)
		}
		if err == nil && used != "" && cfg.Remember {
			a.saveCredential(addr, credAccount, credential{User: usedUser, Pass: used})
		}
		if ctx.Err() != nil && err != nil {
			err = nil // canceled
		}
		if err != nil {
			lg.Info("connection failed", "err", err)
		}
		if usedUser == "" {
			usedUser = user
		}
		a.post(func() { a.connected(t, s, server, addr, usedUser, used, err) })
		if s == nil {
			return
		}
		lg.Info("connected", "security", s.SecurityKind(), "encrypted", s.Encrypted())
		err = s.Run()
		lg.Info("session ended", "err", err)
		a.post(func() { a.disconnected(t, s, err) })
	}()
}

// uiKeyToEvents converts a MyGo InputEvent (InputKeyDown, InputKeyUp, InputText)
// into keymap.Events for platforms without a Win32 keyboard hook (macOS, Linux).
func uiKeyToEvents(ev ui.InputEvent) []keymap.Event {
	switch ev.Kind {
	case ui.InputText:
		var out []keymap.Event
		for _, r := range ev.Text {
			ks := runeToKeySym(r)
			if ks == 0 {
				continue
			}
			out = append(out,
				keymap.Event{Down: true, KeySym: ks},
				keymap.Event{Down: false, KeySym: ks},
			)
		}
		return out
	case ui.InputKeyDown, ui.InputKeyUp:
		down := ev.Kind == ui.InputKeyDown
		code := hidToQEMU(ev.Code)
		ks := uiKeyToKeySym(ev.Key, ev.Code, ev.Mods)
		// When a printable character has no Ctrl/Alt/Super shortcut modifier,
		// let InputText deliver the exact layout-translated Unicode rune on key down.
		if down && ev.Mods&(ui.Ctrl|ui.Alt|ui.Super) == 0 && isPrintableUIKey(ev.Key) {
			return nil
		}
		if code == 0 && ks == 0 {
			return nil
		}
		return []keymap.Event{{Down: down, Code: code, KeySym: ks}}
	default:
		return nil
	}
}

func isPrintableUIKey(k ui.Key) bool {
	return (k >= ui.Key0 && k <= ui.Key9) ||
		(k >= ui.KeyA && k <= ui.KeyZ) ||
		(k >= ui.KeyMinus && k <= ui.KeyBackquote)
}

func runeToKeySym(r rune) uint32 {
	if r >= 0x20 && r <= 0xFF {
		return uint32(r)
	}
	if r > 0xFF {
		return 0x01000000 | uint32(r)
	}
	return 0
}

func uiKeyToKeySym(k ui.Key, code ui.KeyCode, mods ui.Modifiers) uint32 {
	switch k {
	case ui.KeyEnter:
		return keymap.XK_Return
	case ui.KeyEscape:
		return keymap.XK_Escape
	case ui.KeyBackspace:
		return keymap.XK_BackSpace
	case ui.KeyTab:
		return keymap.XK_Tab
	case ui.KeySpace:
		return 0x0020
	case ui.KeyDelete:
		return keymap.XK_Delete
	case ui.KeyInsert:
		return keymap.XK_Insert
	case ui.KeyHome:
		return keymap.XK_Home
	case ui.KeyEnd:
		return keymap.XK_End
	case ui.KeyPageUp:
		return keymap.XK_Prior
	case ui.KeyPageDown:
		return keymap.XK_Next
	case ui.KeyLeft:
		return keymap.XK_Left
	case ui.KeyRight:
		return keymap.XK_Right
	case ui.KeyUp:
		return keymap.XK_Up
	case ui.KeyDown:
		return keymap.XK_Down
	case ui.KeyContextMenu:
		return 0xFF67
	}
	if k >= ui.KeyF1 && k <= ui.KeyF12 {
		return 0xFFBE + uint32(k-ui.KeyF1)
	}
	if k >= ui.KeyA && k <= ui.KeyZ {
		base := uint32('a') + uint32(k-ui.KeyA)
		if mods&ui.Shift != 0 {
			base = uint32('A') + uint32(k-ui.KeyA)
		}
		return base
	}
	if k >= ui.Key0 && k <= ui.Key9 {
		return uint32('0') + uint32(k-ui.Key0)
	}
	// Modifier & lock keys reported via USB HID KeyCode.
	switch code {
	case 0x39: // CapsLock
		return keymap.XK_Caps_Lock
	case 0x47: // ScrollLock
		return keymap.XK_Scroll_Lock
	case 0x53: // NumLock
		return keymap.XK_Num_Lock
	case 0xE0: // ControlLeft
		return keymap.XK_Control_L
	case 0xE1: // ShiftLeft
		return keymap.XK_Shift_L
	case 0xE2: // AltLeft
		return keymap.XK_Alt_L
	case 0xE3: // SuperLeft / MetaLeft
		return keymap.XK_Super_L
	case 0xE4: // ControlRight
		return keymap.XK_Control_R
	case 0xE5: // ShiftRight
		return keymap.XK_Shift_R
	case 0xE6: // AltRight
		return keymap.XK_Alt_R
	case 0xE7: // SuperRight / MetaRight
		return keymap.XK_Super_R
	}
	return 0
}

// hidToQEMU maps USB HID keyboard usage IDs (page 0x07, MyGo ui.KeyCode)
// to QEMU XT scancodes (bit 7 = E0 extended).
var hidToQEMUTable = map[ui.KeyCode]uint32{
	0x04: 0x1E, 0x05: 0x30, 0x06: 0x2E, 0x07: 0x20, 0x08: 0x12, 0x09: 0x21,
	0x0A: 0x22, 0x0B: 0x23, 0x0C: 0x17, 0x0D: 0x24, 0x0E: 0x25, 0x0F: 0x26,
	0x10: 0x32, 0x11: 0x31, 0x12: 0x18, 0x13: 0x19, 0x14: 0x10, 0x15: 0x13,
	0x16: 0x1F, 0x17: 0x14, 0x18: 0x16, 0x19: 0x2F, 0x1A: 0x11, 0x1B: 0x2D,
	0x1C: 0x15, 0x1D: 0x2C,
	0x1E: 0x02, 0x1F: 0x03, 0x20: 0x04, 0x21: 0x05, 0x22: 0x06,
	0x23: 0x07, 0x24: 0x08, 0x25: 0x09, 0x26: 0x0A, 0x27: 0x0B,
	0x28: 0x1C, 0x29: 0x01, 0x2A: 0x0E, 0x2B: 0x0F, 0x2C: 0x39,
	0x2D: 0x0C, 0x2E: 0x0D, 0x2F: 0x1A, 0x30: 0x1B, 0x31: 0x2B,
	0x33: 0x27, 0x34: 0x28, 0x35: 0x29, 0x36: 0x33, 0x37: 0x34, 0x38: 0x35,
	0x39: 0x3A,
	0x3A: 0x3B, 0x3B: 0x3C, 0x3C: 0x3D, 0x3D: 0x3E, 0x3E: 0x3F, 0x3F: 0x40,
	0x40: 0x41, 0x41: 0x42, 0x42: 0x43, 0x43: 0x44, 0x44: 0x57, 0x45: 0x58,
	0x46: 0xB7, 0x47: 0x46, 0x49: 0xD2, 0x4A: 0xC7, 0x4B: 0xC9,
	0x4C: 0xD3, 0x4D: 0xCF, 0x4E: 0xD1, 0x4F: 0xCD, 0x50: 0xCB,
	0x51: 0xD0, 0x52: 0xC8, 0x53: 0x45,
	0xE0: 0x1D, 0xE1: 0x2A, 0xE2: 0x38, 0xE3: 0xDB,
	0xE4: 0x9D, 0xE5: 0x36, 0xE6: 0xB8, 0xE7: 0xDC,
}

func hidToQEMU(code ui.KeyCode) uint32 {
	return hidToQEMUTable[code]
}

// Keep net referenced for rdpDial signature clarity.
var _ func(context.Context, string, string) (net.Conn, error)
