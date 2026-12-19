# MyVNC --serve-hidden: Windows hidden desktop VNC server

`MyVNC.exe --serve-hidden` creates an isolated Win32 desktop (`CreateDesktopW`,
`WinSta0\<name>`) inside your current Windows user session and serves it over
standard VNC (RFB 3.8, Raw and Tight JPEG).

Connect with the MyVNC viewer or `MyVNC --mcp` from another machine (or
loopback) to see and operate background Windows applications—such as
`ego(lite)`—without showing windows on, or stealing mouse/keyboard focus from,
the active `Default` desktop.

## Usage

```sh
# Loopback only without a password (for local MyVNC --mcp or SSH tunnels)
MyVNC.exe --serve-hidden -no-auth -ego

# Listen on LAN / WireGuard with VncAuth password from environment
set MYVNC_HIDDEN_PASSWORD=your-secret
MyVNC.exe --serve-hidden -listen 0.0.0.0:5909 -ego

# Persist ego(lite) profile across runs (skips first-run onboarding)
MyVNC.exe --serve-hidden -no-auth -ego -profile-dir C:\Users\alice\.ego-hidden

# Launch any custom Windows application on the hidden desktop
MyVNC.exe --serve-hidden -no-auth -- notepad.exe
```

Run `MyVNC.exe --serve-hidden -help` for all flags.

## How it works

- **Hidden desktop & lifecycle**: Creates `WinSta0\<name>` without calling
  `SwitchDesktop`. Spawned applications run inside a Windows Job Object with
  `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`, so stopping `--serve-hidden` cleans up
  the entire process tree (including Chromium's browser/GPU/renderer workers)
  and closes the desktop.
- **Composited capture**: A dedicated DPI-aware (`PER_MONITOR_AWARE_V2`) thread
  bound via `SetThreadDesktop` enumerates visible windows on the hidden desktop
  in Z-order and renders each with `PrintWindow(PW_RENDERFULLCONTENT)` onto an
  off-screen canvas, streaming only changed tiles as Tight JPEG (or Raw).
- **Focus-free input**: Pointer and keyboard events never call `SendInput`.
  Clicks, wheel events, titlebar drags, and keystrokes are routed via
  `PostMessageW` to the target window (and deepest visible child, skipping
  Chromium's `Intermediate D3D Window` so input reaches
  `Chrome_RenderWidgetHostHWND`).

## Security & boundaries

- **Safe by default**: Non-loopback `-listen` addresses require
  `MYVNC_HIDDEN_PASSWORD` (VncAuth challenge-response). `-no-auth` is accepted
  only on loopback (`127.0.0.1`, `::1`, `localhost`). Passwords are read only
  from the environment and never logged.
- **Clipboard isolation**: Because all desktops inside `WinSta0` share one
  Windows clipboard, `ClientCutText` is intentionally discarded so hidden
  desktop activity does not overwrite your active desktop's clipboard.
- **Interactive session required**: Must be started inside a logged-in user
  session (not Windows Session 0 services) so `WinSta0` and DWM can render
  hidden desktop windows.
- **Browser profiles**: Always pass an isolated `--user-data-dir` (handled
  automatically by `-ego`); otherwise Chromium delegates to an existing
  foreground browser instance on the `Default` desktop.
