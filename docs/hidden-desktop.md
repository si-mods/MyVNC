# Hidden Desktop: Windows hidden desktop VNC server

Hidden Desktop creates an isolated Win32 desktop (`CreateDesktopW`,
`WinSta0\<name>`) inside your current Windows user session and serves it over
standard VNC (RFB 3.8, Raw and Tight JPEG).

Connect with the MyVNC viewer or `MyVNC --mcp` from another machine (or
loopback) to see and operate background Windows applications—such as
`ego(lite)`—without showing windows on, or stealing mouse/keyboard focus from,
the active `Default` desktop.

There are two ways to start it, with different default ports:

| | Port | Listens on | Runs |
| --- | --- | --- | --- |
| Settings -> Hidden Desktop | 5901 | this computer only, until you allow remote connections | while MyVNC is open |
| `MyVNC.exe --serve-hidden` | 5909 | `127.0.0.1`, until you pass `-listen` | until you stop it |

## From the app

Open Settings -> Hidden Desktop and turn on "Enable Hidden Desktop". It then
starts whenever MyVNC opens. "Open Preview" shows the desktop in a tab;
"Copy Address" and "Copy Password" give what another viewer needs.

- **Startup app**: the ego(lite) browser (the default, which must be
  installed), an empty desktop, or a custom command. The browser keeps its
  profile between runs.
- **Resolution**: 1280x800, 1920x1080 (the default) or 2560x1440.
- **Allow remote connections**: off by default. Turn it on to connect from
  another device.
- **Port**: 1024 to 65535, 5901 by default.
- **VNC password**: generated, and kept in the system credential store.
  "Regenerate" replaces it.

A change to the app, resolution, port or remote access applies at the next
start. "Restart Now" does that and closes the programs on the hidden desktop.

## From the command line

In PowerShell, from the folder with `MyVNC.exe`:

```powershell
# Loopback only without a password (for local MyVNC --mcp or SSH tunnels)
.\MyVNC.exe --serve-hidden -no-auth -ego

# Listen on LAN / WireGuard with a VncAuth password from the environment
$env:MYVNC_HIDDEN_PASSWORD = "your-secret"
.\MyVNC.exe --serve-hidden -listen 0.0.0.0:5909 -ego

# Persist ego(lite) profile across runs (skips first-run onboarding)
.\MyVNC.exe --serve-hidden -no-auth -ego -profile-dir C:\Users\alice\.ego-hidden

# Launch any custom Windows application on the hidden desktop
.\MyVNC.exe --serve-hidden -no-auth -- notepad.exe
```

In Git Bash, set the password in front of the command:

```sh
MYVNC_HIDDEN_PASSWORD=your-secret ./MyVNC.exe --serve-hidden -listen 0.0.0.0:5909 -ego
```

Without `-listen` the address is `127.0.0.1:5909`. Run
`.\MyVNC.exe --serve-hidden -help` for all flags.

## How it works

- **Hidden desktop & lifecycle**: Creates `WinSta0\<name>` without calling
  `SwitchDesktop`. Spawned applications run inside a Windows Job Object with
  `JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE`, so stopping the server cleans up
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

- **Safe by default**: On the command line, non-loopback `-listen` addresses
  require `MYVNC_HIDDEN_PASSWORD` (VncAuth challenge-response). `-no-auth` is accepted
  only on loopback (`127.0.0.1`, `::1`, `localhost`). Passwords are read only
  from the environment and never logged. The server started from Settings
  always asks for its password.
- **Not encrypted**: The password protects only the sign-in; picture and input
  travel in the clear. Outside a network you trust, use a VPN or an SSH tunnel.
  Only the first 8 characters of the password count.
- **Clipboard isolation**: Because all desktops inside `WinSta0` share one
  Windows clipboard, `ClientCutText` is intentionally discarded so hidden
  desktop activity does not overwrite your active desktop's clipboard.
- **Interactive session required**: Must be started inside a logged-in user
  session (not Windows Session 0 services) so `WinSta0` and DWM can render
  hidden desktop windows.
- **Browser profiles**: Always pass an isolated `--user-data-dir` (handled
  automatically by `-ego` and by the ego(lite) startup app); otherwise Chromium
  delegates to an existing foreground browser instance on the `Default`
  desktop.
