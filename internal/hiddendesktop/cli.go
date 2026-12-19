// SPDX-License-Identifier: GPL-2.0-or-later

package hiddendesktop

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
)

const cliUsage = `MyVNC --serve-hidden: serve a Windows hidden desktop (CreateDesktop) over VNC (RFB 3.8).

Clients (MyVNC viewer or "MyVNC --mcp") connect without disturbing the active
Default desktop's windows, focus, or mouse pointer.

Usage:
  MyVNC --serve-hidden [flags] [-- command [args...]]

Flags:
  -listen ADDR      listen address (default "127.0.0.1:5909")
  -desktop NAME     hidden desktop name under WinSta0\ (default "MyVNC-Hidden")
  -width N          virtual canvas width in pixels (default 1920)
  -height N         virtual canvas height in pixels (default 1080)
  -fps N            max incremental frame rate (default 20, range 1..60)
  -quality N        Tight JPEG quality (default 75, range 10..95)
  -ego              launch ego(lite) on the hidden desktop with an isolated profile
  -profile-dir DIR  persistent --user-data-dir for -ego (default: temporary dir)
  -no-auth          allow VNC Security None (loopback listeners only)
  -help             print this help and exit

Environment:
  MYVNC_HIDDEN_PASSWORD   VncAuth password (required unless -no-auth on loopback;
                          never passed on the command line and never logged)

Examples:
  MYVNC_HIDDEN_PASSWORD=secret MyVNC.exe --serve-hidden -listen 0.0.0.0:5909 -ego
  MyVNC.exe --serve-hidden -no-auth -ego -- https://example.com
  MyVNC.exe --serve-hidden -no-auth -- notepad.exe
`

// Options configures a hidden-desktop backend instance.
type Options struct {
	DesktopName string
	Width       int
	Height      int
	LaunchEgo   bool
	ProfileDir  string
	Command     []string
	Log         *slog.Logger
}

// ErrUnsupportedPlatform is returned on non-Windows operating systems.
var ErrUnsupportedPlatform = errors.New("hiddendesktop: --serve-hidden is only supported on Windows")

// Run parses flags for "MyVNC --serve-hidden" and serves until interrupted.
func Run(args []string, out, errw io.Writer) int {
	fs := flag.NewFlagSet("MyVNC --serve-hidden", flag.ContinueOnError)
	fs.SetOutput(errw)
	fs.Usage = func() {}

	listen := fs.String("listen", "127.0.0.1:5909", "listen address")
	desktop := fs.String("desktop", "MyVNC-Hidden", "hidden desktop name")
	width := fs.Int("width", 1920, "canvas width")
	height := fs.Int("height", 1080, "canvas height")
	fps := fs.Int("fps", 20, "max incremental FPS")
	quality := fs.Int("quality", 75, "Tight JPEG quality")
	launchEgo := fs.Bool("ego", false, "launch ego(lite) with an isolated profile")
	profileDir := fs.String("profile-dir", "", "persistent user-data-dir for -ego")
	noAuth := fs.Bool("no-auth", false, "allow Security None (loopback only)")

	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fmt.Fprint(out, cliUsage)
			return 0
		}
		fmt.Fprint(errw, cliUsage)
		return 2
	}

	if *width < 320 || *width > 4096 || *height < 240 || *height > 2160 {
		fmt.Fprintf(errw, "hiddendesktop: invalid canvas size %dx%d (must be 320..4096 x 240..2160)\n", *width, *height)
		return 2
	}

	password := os.Getenv("MYVNC_HIDDEN_PASSWORD")
	if err := validateAuth(*listen, password, *noAuth); err != nil {
		fmt.Fprintf(errw, "hiddendesktop: %v\n", err)
		return 2
	}

	lg := slog.New(slog.NewTextHandler(errw, &slog.HandlerOptions{Level: slog.LevelInfo}))
	backend, err := NewPlatformBackend(Options{
		DesktopName: *desktop,
		Width:       *width,
		Height:      *height,
		LaunchEgo:   *launchEgo,
		ProfileDir:  *profileDir,
		Command:     fs.Args(),
		Log:         lg,
	})
	if err != nil {
		fmt.Fprintf(errw, "hiddendesktop: %v\n", err)
		return 1
	}
	defer func() { _ = backend.Close() }()

	srv, err := NewServer(backend, ServerConfig{
		DesktopName: *desktop,
		Password:    password,
		AllowNoAuth: *noAuth,
		FPS:         *fps,
		JPEGQuality: *quality,
		Log:         lg,
	})
	if err != nil {
		fmt.Fprintf(errw, "hiddendesktop: %v\n", err)
		return 1
	}

	ln, err := net.Listen("tcp", *listen)
	if err != nil {
		fmt.Fprintf(errw, "hiddendesktop: listen %s: %v\n", *listen, err)
		return 1
	}
	defer ln.Close()

	authMode := "vncauth"
	if password == "" && *noAuth {
		authMode = "none (loopback)"
	}
	lg.Info("serving hidden desktop",
		"listen", ln.Addr().String(),
		"desktop", `WinSta0\`+*desktop,
		"size", fmt.Sprintf("%dx%d", *width, *height),
		"fps", *fps,
		"auth", authMode,
	)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if err := srv.Serve(ctx, ln); err != nil {
		fmt.Fprintf(errw, "hiddendesktop: %v\n", err)
		return 1
	}
	return 0
}

func validateAuth(listenAddr, password string, noAuth bool) error {
	host, _, err := net.SplitHostPort(listenAddr)
	if err != nil {
		return fmt.Errorf("invalid -listen address %q: %w", listenAddr, err)
	}
	if password == "" {
		if !noAuth {
			return errors.New("set MYVNC_HIDDEN_PASSWORD or pass -no-auth on loopback")
		}
		if !isLoopbackHost(host) {
			return fmt.Errorf("-no-auth is only allowed on loopback addresses, refusing %q", listenAddr)
		}
	}
	return nil
}

func isLoopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}
