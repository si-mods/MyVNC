// SPDX-License-Identifier: GPL-2.0-or-later

//go:build !windows

package win32

import "errors"

// RDP is unavailable outside Windows.
type RDP struct {
	OnEvent         func(name string, arg int32)
	OnLoginComplete func()
	OnLogonError    func(code int32)
	OnDisconnected  func(reason int32)
	AdviseErr       error
}

func NewRDP(parent uintptr) (*RDP, error) { return nil, errors.New("win32: RDP needs Windows") }
func (r *RDP) Connect(host string, port int, user, password, domain string) error {
	return errors.New("win32: RDP needs Windows")
}
func (r *RDP) Fit(x, y, w, h int32)                            {}
func (r *RDP) Show(show bool)                                  {}
func (r *RDP) Close()                                          { *r = RDP{} }
func (r *RDP) Raise()                                          {}
func (r *RDP) Focus()                                          {}
func (r *RDP) ReleaseKeys()                                    {}
func (r *RDP) Connected() bool                                 { return false }
func (r *RDP) RemoteSize() (w, h int32)                        { return 0, 0 }
func (r *RDP) ResizeRemoteNow(w, h, scale int32) (bool, error) { return false, nil }
func (r *RDP) SetDesktop(w, h int32)                           {}
func (r *RDP) DPIPercent() int32                               { return 100 }
func (r *RDP) Scale() int32                                    { return 0 }
func (r *RDP) SetZoom(percent int32) error                     { return nil }
func (r *RDP) SetSmartSizing(on bool) error                    { return nil }
func (r *RDP) EventIDs() map[string]int32                      { return nil }
func (r *RDP) ErrorDescription(reason int32) string            { return "" }
func (r *RDP) ExtendedReason() int32                           { return 0 }
func ClientRect(hwnd uintptr) (w, h int32)                     { return 0, 0 }
