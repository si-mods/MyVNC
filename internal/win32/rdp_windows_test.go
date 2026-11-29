//go:build windows

// SPDX-License-Identifier: GPL-2.0-or-later

package win32

import (
	"errors"
	"fmt"
	"testing"
)

func TestRDPExcepError(t *testing.T) {
	err := error(&rdpExcepError{
		name:  "UpdateSessionDisplaySettings",
		msg:   "Catastrophic failure",
		scode: rdpEUnexpected,
	})
	if want := "win32: RDP UpdateSessionDisplaySettings: Catastrophic failure (scode 0x8000ffff)"; err.Error() != want {
		t.Errorf("Error() = %q, want %q", err.Error(), want)
	}

	var excep *rdpExcepError
	if !errors.As(err, &excep) {
		t.Fatal("errors.As did not match *rdpExcepError")
	}
	if excep.scode != 0x8000ffff {
		t.Errorf("scode = %#x, want 0x8000ffff", excep.scode)
	}

	wrapped := fmt.Errorf("outer: %w", err)
	var excep2 *rdpExcepError
	if !errors.As(wrapped, &excep2) || excep2.scode != 0x8000ffff {
		t.Errorf("errors.As on wrapped error failed: %v", excep2)
	}

	other := &rdpExcepError{name: "Connect", msg: "failed", scode: 0x80004005}
	var excep3 *rdpExcepError
	if !errors.As(other, &excep3) || excep3.scode == rdpEUnexpected {
		t.Errorf("unexpected match for scode %#x", other.scode)
	}
}
