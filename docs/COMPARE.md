# How MyVNC Compares to Other Remote Desktop Clients

**English** · [简体中文](COMPARE.zh-CN.md)

**MyVNC's core focus**: An open-source (GPL-2.0-or-later), pure-Go, Electron-free native client for **Windows and macOS** that unifies **VNC (RFB), Apple Remote Desktop (ARD High Performance), Microsoft RDP, and a 120 Hz Mac Companion protocol (MDP)** in one tabbed window — purpose-built for **high-frame-rate Windows-to-Mac control** and **direct LAN / WireGuard / Tailscale multi-machine workflows**.

## Feature Matrix

As of December 2026, based on each project's own pages. Features change; check the product's site before you decide.

| Capability | MyVNC | TigerVNC | Jump Desktop | OpenScreens | RustDesk | Parsec |
|---|---|---|---|---|---|---|
| **License & Pricing** | GPL-2.0-or-later open source, free | GPL-2.0 open source, free | Proprietary (free on Windows, Android and web; one-time purchase on macOS and iOS) | GPL-3.0-or-later open source | AGPL-3.0 (paid pro tiers) | Proprietary (4:4:4 requires paid Warp) |
| **Client Platforms** | Windows, macOS | Windows, macOS, Linux | Windows, macOS, iOS, iPadOS, Android (beta), web | macOS, iOS, iPadOS; Linux preview (RDP only) | Windows, macOS, Linux, iOS, Android, web | Windows, macOS, Linux, Android, web |
| **UI Stack** | Pure Go + MyGo native GUI (no Electron) | C++ / FLTK | Native | Native Swift | Rust + Flutter | Native C/C++ |
| **Protocols** | VNC, ARD High Performance, RDP, MDP | VNC (RFB) only | Fluid, RDP, VNC | ARD High Performance, RDP, VNC | Own protocol (open source) | Proprietary streaming |
| **High-FPS Windows → Mac** | ✅ ARD HEVC 4:4:4 + MDP up to 120 Hz | ❌ Standard RFB only | ✅ Fluid protocol | ❌ No Windows client | ✅ Own agent (no native ARD) | ✅ Own agent; no 4:4:4 from Mac hosts |
| **HEVC 4:4:4 Sharp Text** | ✅ Free, native + progressive still sharpening | ❌ | ✅ Fluid | ⚠️ HEVC via Apple Screen Sharing; 4:4:4 not documented | ⚠️ 4:4:4 option, depends on the codec | 💰 Paid subscription, Windows hosts only |
| **Virtual Display on a Mac Host** | ✅ MDP, as the main display | ❌ | ✅ Fluid | ✅ Apple High Performance mode | Not documented | 💰 Paid subscription |
| **Privacy Screen on a Mac Host** | ✅ MDP, on by default | ❌ | ✅ Privacy mode | ✅ Curtain mode | ✅ Privacy mode (since 1.4.6) | 💰 Paid subscription |
| **macOS → Windows RDP** | ✅ Built-in pure-Go RDP 8+ H.264/AVC444 GPU | ❌ | ✅ | ✅ | Own protocol (not native Windows RDP) | ❌ |
| **Lossy VPN / WAN Recovery** | ✅ MDP encrypted UDP + adaptive FEC parity | ❌ TCP head-of-line stalls | ✅ Adaptive UDP | ⚠️ System protocol | ✅ UDP | ✅ UDP |
| **Multi-Protocol Tabs** | ✅ Mix VNC, ARD, MDP, RDP | ❌ Single session per window | ✅ | ✅ | ✅ | ❌ |
| **Cloud Relay / Account Traversal** | ❌ Direct only (LAN / VPN / tunnel) | ❌ Direct only | ✅ Cloud accounts | ❌ Direct (Tailscale/SSH) | ✅ Public / self-hosted relay | ✅ Cloud account |

## When to Choose MyVNC vs. Alternatives

### Choose MyVNC when:
- You control a **Mac from a Windows workstation** (Mac mini, Mac Studio, or MacBook Pro) and want **60–120 fps, crisp HEVC 4:4:4 code text, a physical privacy curtain, and virtual Main Display window gathering (over MDP), or drag-and-drop upload from Explorer (over ARD)** without proprietary subscriptions.
- You manage a mix of **Windows (RDP), macOS (ARD/MDP), and Linux/PiKVM (VNC)** machines over LAN, WireGuard, Tailscale, or ZeroTier and want one fast, native, multi-tab desktop app.
- You want **AI agents (such as Claude Code)** to control VNC, ARD, or MDP desktops via `MyVNC --mcp`, or run background Windows apps without stealing focus via `MyVNC --serve-hidden`.

### Choose another tool when:
- **You need zero-config internet remote support without a VPN**: Use **RustDesk** (public or self-hosted `hbbs`/`hbbr` relays). MyVNC intentionally has no cloud account or relay service.
- **Your daily desktop client is Linux**: Use **Remmina** (multi-protocol Linux manager) or **TigerVNC**. MyVNC currently ships prebuilt desktop releases for Windows and macOS.
- **You need iOS / iPadOS control**: Use **OpenScreens** or **Jump Desktop**; MyVNC targets desktop OSes.
- **Your primary goal is Windows-to-Windows remote gaming with gamepad passthrough**: **Moonlight / Sunshine** or **Parsec** focus specifically on gaming; MyVNC is engineered for coding, desktop productivity, and text clarity.
