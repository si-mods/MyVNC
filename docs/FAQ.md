# MyVNC Frequently Asked Questions (FAQ)

**English** · [简体中文](FAQ.zh-CN.md)

## Controlling a Mac from Windows (ARD & MDP)

### 1. Should I use ARD (`ard://`) or MDP (`mdp://`) to control a Mac from Windows?
Use `ard://` if you do not want to install anything on the Mac — it connects directly to macOS's built-in Screen Sharing with GPU-decoded High Performance video, dynamic resolution, and file transfer. Use `mdp://` (via `MyVNC.app` → **Settings → Share This Mac**) when you want **up to 120 Hz, a physical-display privacy curtain, virtual Main Display window gathering, 48 kHz/AAC audio, and UDP + FEC recovery over VPNs**. MDP does not transfer files; use `ard://` for that. If you connect over `ard://` first while MDP is running, MyVNC detects it and shows a banner in the session; click **Switch to MDP** there to change over.

### 2. Does MyVNC work on a headless Mac mini or a MacBook with its lid closed?
A headless Mac works. In MDP mode, `myvnc-host` creates a `CGVirtualDisplay` sized to your viewer window and promotes it to macOS Main Display (moving the Menu Bar and Dock immediately), so headless Macs work at full resolution without a dummy HDMI plug. Closed-lid use of a MacBook is not supported: MyVNC keeps the Mac from going to sleep when idle during a session, but closing the lid can still put it to sleep and end the session. Keep the lid open.

### 3. How do I hide what I am doing on the Mac's physical screen during a remote session?
MDP enables the **physical display privacy curtain by default**. Borderless black curtains cover every physical display attached to the Mac and are excluded from `ScreenCaptureKit` capture. Pressing `Esc` on the Mac's local keyboard locks the Mac rather than revealing the desktop, and the Mac locks at once if the host crashes under the curtain. To also lock it when the last session ends, turn on **Lock Mac on disconnect** (off by default).

### 4. Can MDP connect when the Mac is locked?
Yes. On macOS 27 and later, MDP supports signing in directly on the lock screen. On earlier macOS versions, MyVNC automatically bridges through macOS Screen Sharing (port 5900) so the login prompt appears immediately, then switches back to MDP once unlocked. Before macOS 27 this needs macOS Screen Sharing turned on (**System Settings → General → Sharing**); otherwise the Mac must be unlocked locally.

### 5. Why is code and UI text sharper in MyVNC than in typical VNC or streaming apps?
Both ARD High Performance and MDP support **HEVC 4:4:4 full-chroma video** when your GPU decoder supports it, eliminating 4:2:0 color bleed on thin colored text. In addition, MDP runs a progressive still refiner (`StillRefiner`) that sharpens static screens step by step within about a second without spiking bandwidth on slow links.

### 6. How do I transfer files between Windows and a Mac?
File transfer works over `ard://` only; MDP sessions do not have it. On Windows, drag files or folders from Explorer onto the session window to upload them to the Mac's Downloads folder. The macOS client has no drag-and-drop upload. Use **Download a file…** in the session panel and enter the path to get files, folders, or symlinks from the Mac, with per-file resume on reconnect and conflict prompts.

## Cross-Platform Protocols & RDP

### 7. Can MyVNC on macOS connect to Windows Remote Desktop (RDP)?
Yes. macOS builds include MyVNC's pure-Go **RDP 8+ (`MS-RDPEGFX`)** stack with TLS/CredSSP (NLA/NTLMv2), H.264 AVC420/AVC444, ClearCodec, RemoteFX Progressive, and Planar decoding rendered on the GPU via VideoToolbox and Metal. Against a Windows 11 host, bandwidth dropped from ~81 Mbit/s to ~1 Mbit/s for the same workload, with dynamic display resize, clipboard sync, and `.rdp` file import/export. Sound is not supported yet on macOS, and the clipboard carries text only.

### 8. How does RDP work on Windows? Are audio and clipboard supported?
On Windows, MyVNC embeds the operating system's native `mstscax.dll` ActiveX control inside a tab, so NLA/CredSSP, RemoteFX/H.264, audio, bidirectional clipboard, and DPI-aware dynamic resize are handled natively by Windows while sharing one tabbed window with your VNC, ARD, and MDP sessions. Press `Ctrl+Alt+Shift+Q` to close the active RDP tab.

### 9. Do multiple open tabs waste CPU or bandwidth in the background?
No. Background tabs stay connected and reconnect automatically if the network drops, while muting audio and throttling High Performance video streams to at most 2 fps with a reduced bitrate cap. Switching back restores full frame rate and requests a keyframe immediately.

## Networking, Security & Architecture

### 10. How does MyVNC perform over WireGuard, Tailscale, or lossy mobile networks?
Use `mdp://` (default port `5910`, TCP + UDP) with the latest MyVNC on both ends. MDP probes link capacity before the first frame, caps bitrate dynamically, switches audio to 128 kbit/s AAC below 5 Mbit/s, and automatically enables 10%–20% UDP forward error correction (FEC) on lossy WAN/VPN links. On a measured 100 ms RTT link with 2% packet loss, scrolling text stays at 47–51 fps with ~15 ms typical latency; if UDP is blocked, MDP falls back to TCP within ~1 second.

### 11. Does MyVNC require an account or third-party relay servers?
No. MyVNC makes direct connections over LAN, WireGuard, Tailscale, ZeroTier, or SSH tunnels, with no cloud account, no telemetry, and no relay servers. Update checks only contact GitHub Releases, and updates are signed.

### 12. Which macOS permissions are required to share a Mac?
Sharing a Mac needs macOS 14 or later; on macOS 13 the app only connects to other computers. In **System Settings → Privacy & Security**, grant `MyVNC` **Screen Recording** (for `ScreenCaptureKit` display and audio capture) and **Accessibility** (for `CGEvent` keyboard/mouse injection and window gather/restore), plus Local Network access for Bonjour discovery.

### 13. Why is MyVNC built in pure Go instead of Electron?
Remote desktop viewers are sensitive to frame latency, memory footprint, zero-copy GPU texture presentation, native keyboard hooks, and multi-session responsiveness. Building in pure Go + MyGo directly on D3D11/Media Foundation (Windows) and Metal/VideoToolbox (macOS) delivers fast startup, single-binary distribution, and low-latency native rendering without bundling a browser engine.
