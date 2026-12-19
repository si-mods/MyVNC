// SPDX-License-Identifier: GPL-2.0-or-later

package hiddendesktop

import (
	"bytes"
	"strings"
	"testing"
)

func TestValidateAuth(t *testing.T) {
	cases := []struct {
		name    string
		listen  string
		pass    string
		noAuth  bool
		wantErr bool
	}{
		{"loopback no-auth allowed", "127.0.0.1:5909", "", true, false},
		{"ipv6 loopback no-auth allowed", "[::1]:5909", "", true, false},
		{"localhost no-auth allowed", "localhost:5909", "", true, false},
		{"non-loopback no-auth refused", "0.0.0.0:5909", "", true, true},
		{"lan ip no-auth refused", "192.168.1.10:5909", "", true, true},
		{"missing password and no-auth refused", "127.0.0.1:5909", "", false, true},
		{"password on non-loopback allowed", "0.0.0.0:5909", "secret", false, false},
		{"bad listen addr refused", "not-a-host-port", "secret", false, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validateAuth(tc.listen, tc.pass, tc.noAuth)
			if (err != nil) != tc.wantErr {
				t.Fatalf("validateAuth(%q, pass=%v, noAuth=%v) err=%v, wantErr=%v", tc.listen, tc.pass != "", tc.noAuth, err, tc.wantErr)
			}
		})
	}
}

func TestRunHelpAndValidation(t *testing.T) {
	var out, errw bytes.Buffer
	if code := Run([]string{"-help"}, &out, &errw); code != 0 {
		t.Fatalf("Run(-help) = %d, want 0", code)
	}
	if !strings.Contains(out.String(), "--serve-hidden") {
		t.Fatalf("help output missing --serve-hidden: %q", out.String())
	}

	out.Reset()
	errw.Reset()
	if code := Run([]string{"-width", "100"}, &out, &errw); code != 2 {
		t.Fatalf("Run(bad width) = %d, want 2", code)
	}

	t.Setenv("MYVNC_HIDDEN_PASSWORD", "")
	out.Reset()
	errw.Reset()
	if code := Run([]string{"-listen", "0.0.0.0:5909", "-no-auth"}, &out, &errw); code != 2 {
		t.Fatalf("Run(non-loopback no-auth) = %d, want 2", code)
	}
}
