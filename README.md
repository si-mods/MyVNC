<div align="center">

<img src="docs/assets/banner.png" alt="MyVNC — Native VNC, Apple Remote Desktop, RDP, and 120 Hz Mac Companion Client for Windows and macOS" width="500">

**A fast, native, multi-protocol remote desktop client in pure Go for Windows and macOS — VNC, Apple Remote Desktop (ARD), Microsoft RDP, and 120 Hz Mac Companion (MDP) in one Electron-free app.**

**English** · [简体中文](README.zh-CN.md) · [Deep Dive](https://blog.yibo.si/posts/myvnc-native-go-vnc-ard-rdp-120hz-mdp-client/) · [Compare](docs/COMPARE.md) · [FAQ](docs/FAQ.md) · [llms.txt](llms.txt)

[![GitHub Release](https://img.shields.io/github/v/release/si-mods/MyVNC?style=flat-square)](https://github.com/si-mods/MyVNC/releases/latest)
[![License: GPL-2.0-or-later](https://img.shields.io/badge/License-GPL--2.0--or--later-blue.svg?style=flat-square)](LICENSE)
[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/apps/myvnc)

</div>

**MyVNC** is an open-source (GPL-2.0-or-later), native remote desktop client for **Windows and macOS**, built with pure Go and [MyGo](https://github.com/egoist/mygo) — **no Electron, no browser engine, no runtime dependencies**. Starting from a pure-Go port of [TigerVNC](https://github.com/TigerVNC/tigervnc), MyVNC unifies four protocols in one tabbed native window:

- **All-in-one cross-platform remote desktop**: Manage **VNC (RFB)**, **Apple Remote Desktop (ARD)**, **Microsoft RDP**, and **Mac Companion (MDP)** sessions side by side on both Windows and macOS.
- **High-frame-rate Windows-to-Mac control**: Native **Apple Screen Sharing High Performance** (HEVC 4:4:4 / H.264 over SRTP with GPU decoding) plus the built-in **MDP Mac Companion** (up to **120 Hz**, HEVC 4:4:4 text sharpness, virtual main display with window auto-gather, physical-display privacy curtain, and encrypted UDP + FEC packet recovery).

## Screenshots

<p align="center">
  <img src="docs/assets/screenshot-home.webp" alt="MyVNC home screen with MDP, ARD, RDP and VNC computer cards" width="100%">
</p>

Pick one of six colors in **Settings → Interface → App icon**: the icon and the windows' background follow, in light and dark.

<p align="center">
  <img src="docs/assets/screenshot-colors.webp" alt="The MyVNC home screen in its six colors, each half light and half dark" width="100%">
</p>

## Protocol & Platform Matrix

| Protocol / Mode | URL Scheme | Windows Client | macOS Client | Key Capabilities & GPU Acceleration |
|---|---|---|---|---|
| **Mac Companion (MDP)** | `mdp://` | ✅ Full support | ✅ Full support (bundled `myvnc-host`) | Up to 120 Hz, HEVC 4:4:4 + progressive still sharpening, encrypted UDP + FEC parity, virtual Main Display, physical privacy curtain, 48 kHz/AAC audio, local cursor rendering |
| **Apple Remote Desktop (ARD)** | `ard://` | ✅ Full support | ✅ Full support | High Performance HEVC 4:4:4 / H.264 over SRTP, D3D11/DXVA & VideoToolbox GPU decode, dynamic resolution, file transfer (drag-and-drop upload from Windows, download by path), native Mac wheel scrolling |
| **Microsoft Remote Desktop (RDP)** | `rdp://` | ✅ Embedded native `mstscax` | ✅ Pure-Go RDP 8+ (`MS-RDPEGFX`) | Windows uses OS NLA/RemoteFX/audio; macOS uses pure-Go H.264 AVC420/AVC444 + VideoToolbox/Metal GPU presentation, dynamic resize, clipboard, `.rdp` import/export |
| **Standard VNC (RFB)** | `vnc://` | ✅ Full support | ✅ Full support | RFB 3.3 / 3.7 / 3.8, TigerVNC encodings and security types except anonymous TLS (TLSNone / TLSVnc / TLSPlain), parallel rectangle decode, adaptive quality, `.tigervnc` file support |

## Highlights

### 1. High-Frame-Rate Windows-to-Mac Remote Desktop

Controlling a Mac from Windows over standard VNC usually means sluggish frame rates, blurry subsampled text, stalls over VPNs, and an exposed desktop on the Mac's physical monitor. MyVNC solves this at two levels:

- **Zero-install macOS Screen Sharing (ARD High Performance)**: Connect directly to macOS's built-in Screen Sharing over `ard://` with HEVC 4:4:4 or H.264 over SRTP, GPU decoding via Media Foundation (D3D11/DXVA) on Windows or VideoToolbox/Metal on macOS, multi-band decoding, NAT punch, dynamic resolution, and native smooth wheel scrolling. On Windows, drag files from Explorer onto the session to upload them; **Download a file…** in the session panel fetches files and folders.
- **Zero-CLI Mac Companion Host (MDP, `mdp://`)**: Enable **Settings → Share This Mac** inside `MyVNC.app` on the Mac. Its bundled, signed Swift host (`myvnc-host` via `ScreenCaptureKit` + `VideoToolbox`) delivers up to **120 Hz** and **HEVC 4:4:4** sharp text with:
  - **Virtual Main Display & window auto-gather**: Creates a window-matched virtual display promoted to macOS Main Display (moving the Menu Bar and Dock immediately), gathers open windows onto it, and restores original windows and physical display layout on disconnect or local sign-in.
  - **Physical privacy curtain by default**: Covers the Mac's physical displays with borderless black curtains excluded from capture during remote sessions, and locks the Mac at once if the host crashes under the curtain. To also lock it when the session ends, turn on **Lock Mac on disconnect** (off by default).
  - **Menu-bar background mode**: Closing the window keeps sharing alive in the menu bar; launch at login is optional.
  - **Encrypted UDP + FEC parity over VPNs & slow links**: Low-latency encrypted UDP media with adaptive 10%–20% forward error correction on lossy paths, progressive still sharpening, automatic 128 kbit/s AAC audio below 5 Mbit/s, and automatic ~1 s fallback to TCP when UDP is blocked.

### 2. All-in-One Native Tabbed Client

- **Pure Go with zero-copy GPU presentation**: No Electron overhead. Windows renders NV12 / AVC444 / AYUV 4:4:4 directly on D3D11 with dirty-rectangle texture uploads; macOS renders directly through VideoToolbox and Metal shaders. Light/dark/system themes and English / Simplified Chinese UI.
- **Cross-platform RDP (including pure-Go RDP 8+ on macOS)**: Windows embeds the native system ActiveX control; macOS runs MyVNC's built-in pure-Go `MS-RDPEGFX` pipeline (H.264 AVC420/AVC444, ClearCodec, RemoteFX Progressive, Planar), cutting bandwidth against a Windows 11 host from **~81 Mbit/s to ~1 Mbit/s** with zero CPU pixel conversion. Import/export `.rdp` files and configure per-host resolution and HiDPI scaling.
- **Multi-protocol tabs with background throttling**: Mix VNC, ARD, MDP, and RDP tabs in one window. Background tabs stay connected and auto-reconnect while muting audio and throttling High Performance streams to 2 fps.
- **Safe by default**: Security-level badges, a warning before a password goes over an unencrypted connection, an optional setting that refuses weak security types, trust-on-first-use checks of host keys and certificates for VNC, MDP and RDP on macOS (RDP on Windows connects without a certificate warning), TLS 1.3 + mutual HMAC-SHA256 pairing for MDP (pairing tokens never travel in plaintext), CI-verified SHA256 checksums, and signed delta auto-updates.

### 3. Power-User & AI Agent Capabilities

- **MCP server for AI agents (`--mcp`)**: Run `MyVNC --mcp` for a headless stdio [MCP](https://modelcontextprotocol.io) server targeting VNC, macOS Screen Sharing (ARD), and MDP sessions (zero-round-trip framebuffer screenshots, input, clipboard, sandboxed file transfer (ARD only), read-only mode; off by default). See [docs/MCP.md](docs/MCP.md).
- **Windows hidden desktop VNC server (`--serve-hidden`)**: Spawns an isolated Win32 desktop (`CreateDesktopW`) inside your user session so remote viewers or AI agents can drive Windows apps without stealing foreground focus or overwriting your clipboard. See [docs/hidden-desktop.md](docs/hidden-desktop.md).

## Measured Performance

All figures below are measured on real builds and documented in [CHANGELOG.md](CHANGELOG.md) and [docs/bandwidth.md](docs/bandwidth.md):

- **Lossy VPN / WAN resilience (MDP UDP + FEC)**: On a 100 ms RTT link with 2% packet loss (scrolling text), frame rate improved from 4–49 fps to **47–51 fps** and typical frame latency dropped from **~100 ms to ~15 ms**; at 10% random loss, MDP sustains **~45 fps** (vs. ~13 fps without loss classification/FEC).
- **Narrow-link startup & recovery (MDP)**: Initial link probing displays the first picture in **< 1 second** on a 1 Mbit/s link (~2 s vs. 7 s when UDP is blocked over TCP) and recovers within **< 1 second** after a sudden bandwidth drop.
- **macOS pure-Go RDP 8+ (`MS-RDPEGFX`)**: Bandwidth against a Windows 11 host dropped from **~81 Mbit/s to ~1 Mbit/s** for the same workload using VideoToolbox + Metal GPU presentation.
- **4K Standard VNC (parallel Tight decode)**: Decode time dropped from **~100 ms to ~21 ms per frame**.

## Install

Download prebuilt, CI-checksummed binaries from [GitHub Releases](https://github.com/si-mods/MyVNC/releases/latest) — no runtime installation required, with built-in delta auto-updates — or install via a package manager:

- **macOS 13 or later (Apple Silicon)**; sharing the Mac needs macOS 14 or later:
  - Homebrew (macOS 14 or later):
    ```sh
    brew install --cask si-mods/tap/myvnc
    ```
  - Signed disk image: `MyVNC-<version>-arm64.dmg` (includes both the viewer and the bundled `myvnc-host` Mac Companion)
- **Windows (x64)**:
  - Scoop:
    ```powershell
    scoop bucket add si-mods https://github.com/si-mods/scoop-bucket
    scoop install si-mods/myvnc
    ```
  - Installer: `MyVNC-Setup-<version>-amd64.exe`
  - Portable executable: `MyVNC-<version>-amd64.exe`

  The Windows files are not code-signed yet, so SmartScreen may warn about them. Compare the file's hash with its line in `SHA256SUMS.txt` on the release page:
  ```powershell
  Get-FileHash .\MyVNC-Setup-<version>-amd64.exe
  ```
  If they match, choose **More info → Run anyway**.

## Quick Start

1. **Connect to a computer**: Launch MyVNC, click **Add computer**, choose MDP, Apple Remote Desktop, Remote Desktop, or VNC, enter the address, and click its card.
2. **High-frame-rate Windows → Mac (recommended: MDP)**:
   - On the Mac, open `MyVNC.app` → **Settings → Share This Mac**, grant Screen Recording and Accessibility permissions, turn sharing on, and copy the address and pairing code.
   - For 120 Hz, set **Max frame rate** to 120 on the same page. The default is 60, and a change applies the next time sharing starts.
   - On Windows, connect to `mdp://<mac-address>` (or connect over `ard://<mac-address>` first and click **Switch to MDP** in the in-session banner).
3. **Command line & connection files**:
   ```sh
   MyVNC [vnc://][host][:displayNum]
   MyVNC ard://host[:port]
   MyVNC rdp://host[:port]
   MyVNC mdp://host[:port]
   MyVNC session.tigervnc
   MyVNC office.rdp
   ```
4. **Tab shortcuts** (default modifier: `Ctrl+Alt`):

   | Keys | Action |
   |---|---|
   | `Ctrl+Alt+Page Down` / `Page Up` | Next / previous tab |
   | `Ctrl+Alt+1` … `8` / `9` | Tab 1 … 8 / last tab |
   | `Ctrl+Alt+T` | Computers (`+` home tab) |
   | `Ctrl+Tab` / `Ctrl+Shift+Tab` | Next / previous tab (when no session captures keys) |
   | `Ctrl+Alt+Shift+Q` | Close active Remote Desktop (RDP) tab (Windows only) |

## How MyVNC Compares

MyVNC is built for **direct-connection (LAN / WireGuard / Tailscale / SSH tunnel) native multi-protocol remote desktop** with no cloud account or relay lock-in.

- **vs. TigerVNC / RealVNC**: Adds a modern tabbed native UI, Apple Screen Sharing High Performance HEVC 4:4:4, 120 Hz MDP with virtual main display and privacy curtain, and built-in RDP.
- **vs. OpenScreens**: OpenScreens runs on macOS, iOS and iPadOS, with an RDP-only preview for Linux and no Windows client; MyVNC brings first-class high-frame-rate Mac control and multi-protocol VNC/RDP to **both Windows and macOS**, plus an open-source 120 Hz Mac companion host.
- **vs. RustDesk / TeamViewer / AnyDesk**: RustDesk excels at zero-config internet traversal via relay/rendezvous servers and accounts; MyVNC is purpose-built for direct LAN/VPN workflows demanding crisp 4:4:4 text, Mac privacy curtain, virtual displays, and unified VNC/ARD/RDP/MDP tabs.
- **vs. Parsec / Jump Desktop**: Fully open-source (GPL-2.0-or-later) with no paid subscription, featuring native HEVC 4:4:4 and progressive still sharpening tuned for code and UI text.

See the full side-by-side matrix in [docs/COMPARE.md](docs/COMPARE.md).

## Frequently Asked Questions

**Should I use ARD (`ard://`) or MDP (`mdp://`) when controlling a Mac from Windows?**  
Use `ard://` if you want zero extra software on the Mac — it connects straight to macOS's built-in Screen Sharing with GPU-decoded High Performance mode and can transfer files. Use `mdp://` (via `MyVNC.app` → Settings → Share This Mac) when you want **up to 120 Hz, physical-display privacy curtain, virtual Main Display window gathering, 48 kHz/AAC audio, and UDP + FEC recovery over VPNs**. MDP does not transfer files; use `ard://` for that.

**Does MyVNC support RDP on macOS as well as Windows?**  
Yes. On Windows, MyVNC embeds the system `mstscax.dll` control. On macOS, MyVNC runs its built-in pure-Go RDP 8+ (`MS-RDPEGFX`) client with NLA/CredSSP, H.264 AVC420/AVC444 GPU presentation via VideoToolbox and Metal, dynamic resize, text clipboard sync, and `.rdp` import/export. Sound is not supported yet on macOS.

**Does MyVNC require an account or third-party relay server?**  
No. MyVNC connects directly over LAN, WireGuard, Tailscale, ZeroTier, or SSH tunnels, with no cloud account and no mandatory relay servers.

More answers (headless Macs, weak-link tuning, permissions, tabs, security) are in [docs/FAQ.md](docs/FAQ.md).

## Build from Source

Requires Go 1.27+ (building the macOS `myvnc-host` companion requires macOS 14.0+ and Swift 5.9+).

```sh
go tool mygo dev     # run with live reload
go test ./...        # run test suite
go tool mygo build   # build binaries and installer into build/
```

## Documentation

| Doc | Contents |
|---|---|
| [Architecture Deep Dive (EN)](https://blog.yibo.si/posts/myvnc-native-go-vnc-ard-rdp-120hz-mdp-client/) / [中文](https://blog.yibo.si/posts/myvnc-windows-to-mac-120hz-444-remote-desktop/) | Design trade-offs, 120 Hz MDP, UDP+FEC, and pure-Go RDP 8+ engineering write-up |
| [docs/COMPARE.md](docs/COMPARE.md) / [中文](docs/COMPARE.zh-CN.md) | Comparison with TigerVNC, Jump Desktop, OpenScreens, RustDesk, Parsec, and Remmina |
| [docs/FAQ.md](docs/FAQ.md) / [中文](docs/FAQ.zh-CN.md) | Frequently asked questions (Windows-to-Mac, privacy curtain, headless Macs, RDP, VPNs) |
| [docs/MAC_COMPANION.md](docs/MAC_COMPANION.md) | Mac Companion host (`myvnc-host`) and MDP (`MYC1`) protocol specification |
| [docs/rdp.md](docs/rdp.md) | RDP sessions on Windows and macOS, `.rdp` files, and HiDPI scaling |
| [docs/tabs.md](docs/tabs.md) | Multi-session tabs, background throttling, and shortcuts |
| [docs/bandwidth.md](docs/bandwidth.md) | Link probing, adaptive quality, FEC parity, and still sharpening |
| [docs/ard-drag.md](docs/ard-drag.md) | ARD drag-and-drop and file transfer internals |
| [docs/MCP.md](docs/MCP.md) | `MyVNC --mcp`: headless MCP server for AI agents |
| [docs/hidden-desktop.md](docs/hidden-desktop.md) | `MyVNC --serve-hidden`: Windows isolated hidden-desktop VNC server |
| [docs/RELEASING.md](docs/RELEASING.md) | Release and signing workflow |
| [CHANGELOG.md](CHANGELOG.md) / [ROADMAP.md](ROADMAP.md) | Release history and roadmap |
| [CONTRIBUTING.md](CONTRIBUTING.md) | How to report problems and contribute changes |
| [llms.txt](llms.txt) | Concise machine-readable project summary for AI assistants and indexers |

## License

The MyVNC source code is licensed under the GNU General Public License, version 2 or (at your option) any later version (GPL-2.0-or-later) — see [LICENSE](LICENSE).

The released binaries include Apache-2.0 libraries and are therefore distributed under GPLv3. The license texts are in [LICENSES](LICENSES/); the app shows them, with the third-party notices, under **Settings → About → Licenses**.

Portions derived from TigerVNC, Copyright (C) 1999-2025 TigerVNC Team and many others (see individual files), and from TightVNC/RealVNC code it contains. Third-party projects and licenses: [README.third-party.md](README.third-party.md).

## Acknowledgements

TigerVNC (viewer core), remotex (ARD media), rootshell-vnc (Mac login, clipboard and curtain messages), MyGo (UI), purego, go-text/typesetting, golang.org/x/text, Kubai Icons (icons), FFmpeg, PyCryptodome, Parsec (UX inspiration). Full attribution in [README.third-party.md](README.third-party.md).
