// SPDX-License-Identifier: GPL-2.0-or-later

package hiddendesktop

import (
	"slices"
	"testing"
)

func TestSplitCommand(t *testing.T) {
	for _, tc := range []struct {
		line string
		want []string
	}{
		{`notepad.exe C:\notes.txt`, []string{"notepad.exe", `C:\notes.txt`}},
		{` "C:\Program Files\App\app.exe" --name "two words" `, []string{`C:\Program Files\App\app.exe`, "--name", "two words"}},
		// CreateProcess finds this one after the parts are joined again.
		{`C:\Program Files\App\app.exe`, []string{`C:\Program`, `Files\App\app.exe`}},
		{"", nil},
	} {
		if got := SplitCommand(tc.line); !slices.Equal(got, tc.want) {
			t.Errorf("SplitCommand(%q) = %q, want %q", tc.line, got, tc.want)
		}
	}
}
