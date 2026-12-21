// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func TestMacHostLaunchAgentPlistContents(t *testing.T) {
	if runtime.GOOS != "darwin" {
		if _, err := renderMacHostLaunchAgentPlist("/Applications/MyVNC.app/Contents/MacOS/MyVNC"); !errors.Is(err, errMacHostLaunchAgentUnsupported) {
			t.Fatalf("non-darwin render err = %v, want errMacHostLaunchAgentUnsupported", err)
		}
		return
	}

	if _, err := renderMacHostLaunchAgentPlist("   "); err == nil {
		t.Fatal("expected error for blank executable path")
	}

	execPath := "/Applications/MyVNC & Co.app/Contents/MacOS/MyVNC"
	raw, err := renderMacHostLaunchAgentPlist(execPath)
	if err != nil {
		t.Fatalf("renderMacHostLaunchAgentPlist: %v", err)
	}
	text := string(raw)

	// Ensure rendered plist is well-formed XML.
	dec := xml.NewDecoder(bytes.NewReader(raw))
	for {
		if _, err := dec.Token(); err != nil {
			if errors.Is(err, io.EOF) {
				break
			}
			t.Fatalf("rendered plist is not valid XML: %v\n%s", err, text)
		}
	}

	for _, want := range []string{
		`<?xml version="1.0" encoding="UTF-8"?>`,
		`<plist version="1.0">`,
		"<key>Label</key>\n\t<string>simods.myvnc.host</string>",
		"<key>ProgramArguments</key>",
		"<string>/Applications/MyVNC &amp; Co.app/Contents/MacOS/MyVNC</string>",
		"<string>--background-host</string>",
		"<key>RunAtLoad</key>\n\t<true/>",
		"<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>",
		"<key>LimitLoadToSessionType</key>\n\t<string>Aqua</string>",
		"<key>ProcessType</key>\n\t<string>Interactive</string>",
		"<key>ThrottleInterval</key>\n\t<integer>5</integer>",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("plist missing %q\nfull plist:\n%s", want, text)
		}
	}
}

func TestMacHostLaunchAgentInstallUninstallRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "LaunchAgents")

	if runtime.GOOS != "darwin" {
		if macHostLaunchAgentSupported() {
			t.Fatal("expected macHostLaunchAgentSupported() == false off darwin")
		}
		if isMacHostLaunchAgentInstalledInDir(dir) {
			t.Fatal("expected not installed off darwin")
		}
		if _, err := installMacHostLaunchAgentInDir(dir, "/tmp/MyVNC"); !errors.Is(err, errMacHostLaunchAgentUnsupported) {
			t.Fatalf("non-darwin install err = %v, want unsupported", err)
		}
		if err := uninstallMacHostLaunchAgentInDir(dir); !errors.Is(err, errMacHostLaunchAgentUnsupported) {
			t.Fatalf("non-darwin uninstall err = %v, want unsupported", err)
		}
		return
	}

	if !macHostLaunchAgentSupported() {
		t.Fatal("expected macHostLaunchAgentSupported() == true on darwin")
	}
	if isMacHostLaunchAgentInstalledInDir(dir) {
		t.Fatal("expected LaunchAgent not installed before install")
	}

	exec1 := "/Applications/MyVNC.app/Contents/MacOS/MyVNC"
	plistPath, err := installMacHostLaunchAgentInDir(dir, exec1)
	if err != nil {
		t.Fatalf("installMacHostLaunchAgentInDir: %v", err)
	}
	wantPath := filepath.Join(dir, "simods.myvnc.host.plist")
	if plistPath != wantPath {
		t.Fatalf("plistPath = %q, want %q", plistPath, wantPath)
	}
	if !isMacHostLaunchAgentInstalledInDir(dir) {
		t.Fatal("expected LaunchAgent installed after install")
	}

	info, err := os.Stat(plistPath)
	if err != nil {
		t.Fatalf("stat plist: %v", err)
	}
	if mode := info.Mode().Perm(); mode != 0o644 {
		t.Fatalf("plist mode = %o, want 0644", mode)
	}
	data, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatalf("read plist: %v", err)
	}
	if !strings.Contains(string(data), exec1) {
		t.Fatalf("installed plist missing executable path %q", exec1)
	}

	// Re-installing updates executable path atomically.
	exec2 := "/opt/custom/MyVNC.app/Contents/MacOS/MyVNC"
	if _, err := installMacHostLaunchAgentInDir(dir, exec2); err != nil {
		t.Fatalf("re-install: %v", err)
	}
	data2, err := os.ReadFile(plistPath)
	if err != nil {
		t.Fatalf("read updated plist: %v", err)
	}
	if !strings.Contains(string(data2), "<string>"+exec2+"</string>") || strings.Contains(string(data2), "<string>"+exec1+"</string>") {
		t.Fatalf("updated plist did not replace executable path:\n%s", string(data2))
	}

	// Uninstall removes the plist and is idempotent on repeat calls.
	if err := uninstallMacHostLaunchAgentInDir(dir); err != nil {
		t.Fatalf("uninstallMacHostLaunchAgentInDir: %v", err)
	}
	if isMacHostLaunchAgentInstalledInDir(dir) {
		t.Fatal("expected LaunchAgent not installed after uninstall")
	}
	if err := uninstallMacHostLaunchAgentInDir(dir); err != nil {
		t.Fatalf("second uninstall should be idempotent, got: %v", err)
	}
}

func TestMacHostLaunchAgentLaunchctlWrappers(t *testing.T) {
	if runtime.GOOS != "darwin" {
		if err := launchctlBootstrapMacHost(context.Background(), "/tmp/p.plist"); !errors.Is(err, errMacHostLaunchAgentUnsupported) {
			t.Fatalf("non-darwin bootstrap err = %v", err)
		}
		if err := launchctlBootoutMacHost(context.Background()); !errors.Is(err, errMacHostLaunchAgentUnsupported) {
			t.Fatalf("non-darwin bootout err = %v", err)
		}
		return
	}

	var calls [][]string
	orig := runLaunchctl
	runLaunchctl = func(_ context.Context, args ...string) error {
		calls = append(calls, slices.Clone(args))
		return nil
	}
	t.Cleanup(func() { runLaunchctl = orig })

	plistPath := filepath.Join(t.TempDir(), macHostLaunchAgentPlistName)
	if err := launchctlBootoutMacHost(context.Background()); err != nil {
		t.Fatalf("launchctlBootoutMacHost: %v", err)
	}
	if err := launchctlBootstrapMacHost(context.Background(), plistPath); err != nil {
		t.Fatalf("launchctlBootstrapMacHost: %v", err)
	}

	uid := os.Getuid()
	wantCalls := [][]string{
		{"bootout", fmt.Sprintf("gui/%d/%s", uid, macHostLaunchAgentLabel)},
		{"bootstrap", fmt.Sprintf("gui/%d", uid), plistPath},
	}
	if len(calls) != len(wantCalls) {
		t.Fatalf("launchctl calls = %v, want %v", calls, wantCalls)
	}
	for i := range wantCalls {
		if !slices.Equal(calls[i], wantCalls[i]) {
			t.Errorf("call[%d] = %v, want %v", i, calls[i], wantCalls[i])
		}
	}
}
