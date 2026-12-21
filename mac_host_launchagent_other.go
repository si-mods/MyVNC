//go:build !darwin

// SPDX-License-Identifier: GPL-2.0-or-later

package main

import (
	"context"
	"errors"
	"path/filepath"
)

const (
	macHostLaunchAgentLabel            = "simods.myvnc.host"
	macHostLaunchAgentPlistName        = macHostLaunchAgentLabel + ".plist"
	macHostLaunchAgentBackgroundFlag   = "--background-host"
	macHostLaunchAgentThrottleInterval = 5
)

var errMacHostLaunchAgentUnsupported = errors.New("mac host launch agent is only supported on macOS")

var runLaunchctl = func(context.Context, ...string) error {
	return errMacHostLaunchAgentUnsupported
}

func macHostLaunchAgentSupported() bool { return false }

func macHostLaunchAgentDir() (string, error) {
	return "", errMacHostLaunchAgentUnsupported
}

func macHostLaunchAgentPlistPath(dir string) string {
	return filepath.Join(dir, macHostLaunchAgentPlistName)
}

func renderMacHostLaunchAgentPlist(string) ([]byte, error) {
	return nil, errMacHostLaunchAgentUnsupported
}

func installMacHostLaunchAgentInDir(string, string) (string, error) {
	return "", errMacHostLaunchAgentUnsupported
}

func uninstallMacHostLaunchAgentInDir(string) error {
	return errMacHostLaunchAgentUnsupported
}

func isMacHostLaunchAgentInstalledInDir(string) bool {
	return false
}

func launchctlBootstrapMacHost(context.Context, string) error {
	return errMacHostLaunchAgentUnsupported
}

func launchctlBootoutMacHost(context.Context) error {
	return errMacHostLaunchAgentUnsupported
}

func installMacHostLaunchAgent(string) error {
	return errMacHostLaunchAgentUnsupported
}

func uninstallMacHostLaunchAgent() error {
	return errMacHostLaunchAgentUnsupported
}

func isMacHostLaunchAgentInstalled() bool {
	return false
}
