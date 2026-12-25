# MyVNC 与同类远程桌面工具对比

[English](COMPARE.md) · **简体中文**

**MyVNC 的核心定位**：面向 **Windows 与 macOS** 的开源（GPL-2.0）、纯 Go 原生多协议直连客户端，在一个无 Electron 的多标签窗口中统一支持 **VNC、Apple 远程桌面（ARD 高性能）、微软 RDP 与 120 Hz Mac Companion（MDP）**，特别针对「**Windows 高帧率控 Mac**」与「**局域网 / WireGuard / Tailscale 多机管理**」做了深度优化。

## 核心特性横向对比

| 维度 | MyVNC | TigerVNC | Jump Desktop | OpenScreens | RustDesk | Parsec |
|---|---|---|---|---|---|---|
| **开源协议 / 收费** | GPL-2.0 免费开源 | GPL-2.0 免费开源 | 闭源商业软件（付费） | 开源 | AGPL-3.0 开源（商业版付费） | 闭源（4:4:4 等需付费订阅） |
| **客户端平台** | Windows、macOS | Windows、macOS、Linux | Windows、macOS、iOS | macOS、iOS、iPadOS | Win/Mac/Linux/移动端 | Windows、macOS、Linux |
| **技术栈** | 纯 Go + MyGo 原生 GUI（无 Electron） | C++ / FLTK | 原生 | Swift 原生 | Rust + Flutter | C/C++ 原生 |
| **支持协议** | VNC、ARD 高性能、RDP、MDP | 仅 VNC (RFB) | Fluid、RDP、VNC | ARD 高性能、RDP、VNC | 自研协议 | 自研低延迟串流协议 |
| **Windows 控 Mac 高帧率** | ✅ ARD HEVC 4:4:4 + MDP 最高 120 Hz | ❌ 仅传统 RFB，帧率低 | ✅ Fluid 协议 | ❌ 无 Windows 客户端 | ✅ 支持，但无原生 ARD/虚拟主屏归集 | ⚠️ Mac 宿主能力受限且 4:4:4 付费 |
| **HEVC 4:4:4 锐利文字** | ✅ 免费原生支持 + 静止帧锐化 | ❌ | ✅ Fluid 支持 | ✅ 走 Apple 屏幕共享 | ⚠️ 依赖编码配置 | 💰 需 Warp 付费订阅 |
| **Mac 虚拟主屏 + 隐私黑屏 + 合盖防休眠** | ✅ MDP 开箱内置 | ❌ | ✅ Fluid 支持 | ⚠️ 依赖系统屏幕共享 | ❌ | ❌ |
| **macOS 连 Windows RDP** | ✅ 内置纯 Go RDP 8+ H.264/AVC444 GPU | ❌ | ✅ | ✅ | 仅自研协议（不走系统 RDP） | ❌ |
| **弱网 / VPN 丢包抗性** | ✅ MDP 加密 UDP + 自适应 FEC 纠错 | ❌ 纯 TCP 易队头阻塞 | ✅ UDP 自适应 | ⚠️ 依赖系统协议 | ✅ UDP | ✅ UDP |
| **多协议单窗口标签页** | ✅ VNC/ARD/MDP/RDP 混开 | ❌ 单窗口单会话 | ✅ | ✅ | ✅ | ❌ |
| **公网中继 / 账号免组网** | ❌ 仅直连（需局域网/VPN/隧道） | ❌ 仅直连 | ✅ 内置账号穿透 | ❌ 直连（配合 Tailscale/SSH） | ✅ 公共/自建中继 | ✅ 云账号穿透 |

## 不同场景怎么选？

### 什么时候选 MyVNC？
- 你用 **Windows 主力机远程控制 Mac**（如 Mac mini / MacBook Pro），希望获得 **60–120 fps、HEVC 4:4:4 清晰代码文字、物理屏隐私黑屏、合盖不休眠、虚拟主屏自动归集、拖放传文件**，并且不想买订阅或闭源软件。
- 你日常同时维护 **Windows（RDP）、Mac（ARD/MDP）和 Linux/KVM（VNC）** 多台机器，想用一个启动快、内存低的原生多标签客户端全部收口，且已在局域网或 WireGuard / Tailscale / ZeroTier 组网内。
- 你需要把远程桌面能力接给 **AI Agent（Claude Code 等）**，希望用同一工具的 `--mcp`（控 Mac/VNC/MDP）或 Windows `--serve-hidden`（不抢焦点的后台隐藏桌面）。

### 什么时候选其他工具更合适？
- **需要给外网家人/客户做零配置远程协助（无 VPN 组网）**：选 **RustDesk**（自带中继/自建 `hbbs`/`hbbr`）或商业远程协助工具；MyVNC 不提供公网账号与中继服务器。
- **主力客户端系统是 Linux 桌面**：选 **Remmina**（Linux 下最成熟的多协议管理器）或 **TigerVNC**；目前 MyVNC 预构建桌面客户端聚焦 Windows 与 macOS。
- **只需要在 iPhone / iPad 上控制 Mac**：选 **OpenScreens** 或 **Jump Desktop**；MyVNC 目前为桌面端应用。
- **核心诉求是 Windows 间超低延迟远程打游戏（含手柄直通）**：**Parsec** 或 **Moonlight / Sunshine** 在游戏手柄与音画同步生态上更专注；MyVNC 侧重开发、办公与清晰文字体验。
