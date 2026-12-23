//go:build darwin

// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	macHostLaunchAgentLabel            = "simods.myvnc.host"
	macHostLaunchAgentPlistName        = macHostLaunchAgentLabel + ".plist"
	macHostLaunchAgentBackgroundFlag   = "--background-host"
	macHostLaunchAgentThrottleInterval = 5
	macHostLaunchctlTimeout            = 5 * time.Second
)

var errMacHostLaunchAgentUnsupported = errors.New("mac host launch agent is only supported on macOS")

// runLaunchctl is overridable in tests so launchctl wrappers never touch the
// real user session during unit tests.
var runLaunchctl = defaultRunLaunchctl

func defaultRunLaunchctl(ctx context.Context, args ...string) error {
	cctx, cancel := context.WithTimeout(ctx, macHostLaunchctlTimeout)
	defer cancel()
	return exec.CommandContext(cctx, "launchctl", args...).Run()
}

func macHostLaunchAgentSupported() bool { return true }

// macHostLaunchAgentDir returns ~/Library/LaunchAgents on macOS.
func macHostLaunchAgentDir() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("mac host launch agent: resolve home dir: %w", err)
	}
	if strings.TrimSpace(home) == "" {
		return "", errors.New("mac host launch agent: empty home dir")
	}
	return filepath.Join(home, "Library", "LaunchAgents"), nil
}

// macHostLaunchAgentPlistPath returns the plist path within dir.
func macHostLaunchAgentPlistPath(dir string) string {
	return filepath.Join(dir, macHostLaunchAgentPlistName)
}

func xmlEscapeString(s string) (string, error) {
	var buf bytes.Buffer
	if err := xml.EscapeText(&buf, []byte(s)); err != nil {
		return "", err
	}
	return buf.String(), nil
}

// renderMacHostLaunchAgentPlist renders the Yosei-style macOS LaunchAgent XML
// plist for launching MyVNC's background Mac Companion Host at login and
// restarting on crash (KeepAlive.SuccessfulExit = false) while staying stopped
// on a clean exit 0.
func renderMacHostLaunchAgentPlist(execPath string) ([]byte, error) {
	execPath = strings.TrimSpace(execPath)
	if execPath == "" {
		return nil, errors.New("mac host launch agent: executable path is required")
	}
	escapedLabel, err := xmlEscapeString(macHostLaunchAgentLabel)
	if err != nil {
		return nil, err
	}
	escapedExec, err := xmlEscapeString(execPath)
	if err != nil {
		return nil, err
	}
	escapedFlag, err := xmlEscapeString(macHostLaunchAgentBackgroundFlag)
	if err != nil {
		return nil, err
	}

	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n")
	b.WriteString(`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n")
	b.WriteString(`<plist version="1.0">` + "\n")
	b.WriteString("<dict>\n")
	fmt.Fprintf(&b, "\t<key>Label</key>\n\t<string>%s</string>\n", escapedLabel)
	b.WriteString("\t<key>ProgramArguments</key>\n\t<array>\n")
	fmt.Fprintf(&b, "\t\t<string>%s</string>\n", escapedExec)
	fmt.Fprintf(&b, "\t\t<string>%s</string>\n", escapedFlag)
	b.WriteString("\t</array>\n")
	b.WriteString("\t<key>RunAtLoad</key>\n\t<true/>\n")
	b.WriteString("\t<key>KeepAlive</key>\n\t<dict>\n\t\t<key>SuccessfulExit</key>\n\t\t<false/>\n\t</dict>\n")
	b.WriteString("\t<key>LimitLoadToSessionType</key>\n\t<string>Aqua</string>\n")
	b.WriteString("\t<key>ProcessType</key>\n\t<string>Interactive</string>\n")
	fmt.Fprintf(&b, "\t<key>ThrottleInterval</key>\n\t<integer>%d</integer>\n", macHostLaunchAgentThrottleInterval)
	b.WriteString("</dict>\n")
	b.WriteString("</plist>\n")
	return []byte(b.String()), nil
}

// installMacHostLaunchAgentInDir writes simods.myvnc.host.plist atomically into
// dir without invoking launchctl (safe for unit tests using t.TempDir()).
func installMacHostLaunchAgentInDir(dir, execPath string) (string, error) {
	if strings.TrimSpace(dir) == "" {
		return "", errors.New("mac host launch agent: directory is required")
	}
	data, err := renderMacHostLaunchAgentPlist(execPath)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("mac host launch agent: create dir: %w", err)
	}
	target := macHostLaunchAgentPlistPath(dir)
	tmp, err := os.CreateTemp(dir, ".simods.myvnc.host.*.plist.tmp")
	if err != nil {
		return "", fmt.Errorf("mac host launch agent: create temp file: %w", err)
	}
	tmpName := tmp.Name()
	cleanup := func() { _ = os.Remove(tmpName) }
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", fmt.Errorf("mac host launch agent: write plist: %w", err)
	}
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		cleanup()
		return "", fmt.Errorf("mac host launch agent: chmod plist: %w", err)
	}
	if err := tmp.Close(); err != nil {
		cleanup()
		return "", fmt.Errorf("mac host launch agent: close plist: %w", err)
	}
	if err := os.Rename(tmpName, target); err != nil {
		cleanup()
		return "", fmt.Errorf("mac host launch agent: rename plist: %w", err)
	}
	return target, nil
}

// uninstallMacHostLaunchAgentInDir removes simods.myvnc.host.plist from dir
// without invoking launchctl. Removing a non-existent plist succeeds cleanly.
func uninstallMacHostLaunchAgentInDir(dir string) error {
	if strings.TrimSpace(dir) == "" {
		return errors.New("mac host launch agent: directory is required")
	}
	err := os.Remove(macHostLaunchAgentPlistPath(dir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// isMacHostLaunchAgentInstalledInDir reports whether simods.myvnc.host.plist
// exists as a regular file inside dir.
func isMacHostLaunchAgentInstalledInDir(dir string) bool {
	if strings.TrimSpace(dir) == "" {
		return false
	}
	info, err := os.Stat(macHostLaunchAgentPlistPath(dir))
	return err == nil && !info.IsDir()
}

func macHostLaunchctlDomain() string {
	return fmt.Sprintf("gui/%d", os.Getuid())
}

func macHostLaunchctlServiceTarget() string {
	return fmt.Sprintf("gui/%d/%s", os.Getuid(), macHostLaunchAgentLabel)
}

// launchctlBootstrapMacHost loads plistPath into the user's GUI launchd domain.
func launchctlBootstrapMacHost(ctx context.Context, plistPath string) error {
	return runLaunchctl(ctx, "bootstrap", macHostLaunchctlDomain(), plistPath)
}

// launchctlBootoutMacHost unloads the LaunchAgent from the user's GUI launchd domain.
func launchctlBootoutMacHost(ctx context.Context) error {
	return runLaunchctl(ctx, "bootout", macHostLaunchctlServiceTarget())
}

func resolveMacHostLaunchExecutable(execPath string) (string, error) {
	if p := strings.TrimSpace(execPath); p != "" {
		return p, nil
	}
	exe, err := os.Executable()
	if err != nil {
		return "", fmt.Errorf("mac host launch agent: resolve executable: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil && resolved != "" {
		return resolved, nil
	}
	return exe, nil
}

// startedByLaunchAgent reports whether launchd runs this process as the
// LaunchAgent: a bootout would end it, and the sharing with it.
func startedByLaunchAgent() bool {
	return os.Getenv("XPC_SERVICE_NAME") == macHostLaunchAgentLabel
}

// installMacHostLaunchAgent installs ~/Library/LaunchAgents/simods.myvnc.host.plist
// and best-effort bootstraps it into the current GUI launchd session (non-fatal
// when running headless without an Aqua session).
func installMacHostLaunchAgent(execPath string) error {
	exe, err := resolveMacHostLaunchExecutable(execPath)
	if err != nil {
		return err
	}
	dir, err := macHostLaunchAgentDir()
	if err != nil {
		return err
	}
	plistPath, err := installMacHostLaunchAgentInDir(dir, exe)
	if err != nil {
		return err
	}
	if startedByLaunchAgent() {
		return nil // loaded already; unloading it would end this process
	}
	ctx := context.Background()
	_ = launchctlBootoutMacHost(ctx)
	_ = launchctlBootstrapMacHost(ctx, plistPath)
	return nil
}

// uninstallMacHostLaunchAgent best-effort boots out the LaunchAgent from launchd
// and removes ~/Library/LaunchAgents/simods.myvnc.host.plist.
func uninstallMacHostLaunchAgent() error {
	dir, err := macHostLaunchAgentDir()
	if err != nil {
		return err
	}
	if !startedByLaunchAgent() {
		_ = launchctlBootoutMacHost(context.Background())
	}
	return uninstallMacHostLaunchAgentInDir(dir)
}

// isMacHostLaunchAgentInstalled reports whether ~/Library/LaunchAgents/simods.myvnc.host.plist exists.
func isMacHostLaunchAgentInstalled() bool {
	dir, err := macHostLaunchAgentDir()
	if err != nil {
		return false
	}
	return isMacHostLaunchAgentInstalledInDir(dir)
}
