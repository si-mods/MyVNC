// SPDX-License-Identifier: GPL-2.0-or-later

package win32

// TouchPhase is what a finger did.
type TouchPhase int

const (
	TouchDown TouchPhase = iota
	TouchMove
	TouchUp // lifted, or canceled
)

// Touch is a finger's WM_POINTER message: X and Y are DIPs in the client
// area of the window given to InstallTouch, which mygo's views use.
type Touch struct {
	ID    uint32
	Phase TouchPhase
	X, Y  float32
}
