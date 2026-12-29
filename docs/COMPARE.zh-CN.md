# MyVNC 与同类远程桌面工具对比

[English](COMPARE.md) · **简体中文**

**MyVNC 的核心定位**：面向 **Windows 与 macOS** 的开源（GPL-2.0-or-later）、纯 Go 原生多协议直连客户端，在一个无 Electron 的多标签窗口中统一支持 **VNC、Apple 远程桌面（ARD 高性能）、微软 RDP 与 120 Hz Mac Companion（MDP）**，特别针对「**Windows 高帧率控 Mac**」与「**局域网 / WireGuard / Tailscale 多机管理**」做了深度优化。

## 核心特性横向对比

以下内容截至 2026 年 12 月，依据各产品官方页面整理。功能会变化，选择前请以官网为准。

| 维度 | MyVNC | TigerVNC | Jump Desktop | OpenScreens | RustDesk | Parsec |
|---|---|---|---|---|---|---|
| **开源协议 / 收费** | GPL-2.0-or-later 免费开源 | GPL-2.0 免费开源 | 闭源（Windows、Android 和网页版免费；macOS 和 iOS 版一次性买断） | GPL-3.0-or-later 开源 | AGPL-3.0 开源（商业版付费） | 闭源（4:4:4 等需付费订阅） |
| **客户端平台** | Windows、macOS | Windows、macOS、Linux | Windows、macOS、iOS、iPadOS、Android（测试版）、网页 | macOS、iOS、iPadOS；Linux 预览版（仅 RDP） | Windows、macOS、Linux、iOS、Android、网页 | Windows、macOS、Linux、Android、网页 |
| **技术栈** | 纯 Go + MyGo 原生 GUI（无 Electron） | C++ / FLTK | 原生 | Swift 原生 | Rust + Flutter | C/C++ 原生 |
| **支持协议** | VNC、ARD 高性能、RDP、MDP | 仅 VNC (RFB) | Fluid、RDP、VNC | ARD 高性能、RDP、VNC | 自有协议（开源） | 自研低延迟串流协议 |
| **Windows 控 Mac 高帧率** | ✅ ARD HEVC 4:4:4 + MDP 最高 120 Hz | ❌ 仅传统 RFB，帧率低 | ✅ Fluid 协议 | ❌ 无 Windows 客户端 | ✅ 自有被控端（无原生 ARD） | ✅ 自有被控端；Mac 被控时没有 4:4:4 |
| **HEVC 4:4:4 锐利文字** | ✅ 免费原生支持 + 静止帧锐化 | ❌ | ✅ Fluid 支持 | ⚠️ 经 Apple 屏幕共享使用 HEVC，官方未说明 4:4:4 | ⚠️ 有 4:4:4 选项，取决于编码格式 | 💰 需付费订阅，且仅限 Windows 被控端 |
| **被控 Mac 的虚拟显示器** | ✅ MDP，并设为主屏 | ❌ | ✅ Fluid 支持 | ✅ Apple 高性能模式 | 官方未说明 | 💰 需付费订阅 |
| **被控 Mac 的隐私黑屏** | ✅ MDP，默认开启 | ❌ | ✅ 隐私模式 | ✅ Curtain 模式 | ✅ 隐私模式（1.4.6 起） | 💰 需付费订阅 |
| **macOS 连 Windows RDP** | ✅ 内置纯 Go RDP 8+ H.264/AVC444 GPU | ❌ | ✅ | ✅ | 仅自研协议（不走系统 RDP） | ❌ |
| **弱网 / VPN 丢包抗性** | ✅ MDP 加密 UDP + 自适应 FEC 纠错 | ❌ 纯 TCP 易队头阻塞 | ✅ UDP 自适应 | ⚠️ 依赖系统协议 | ✅ UDP | ✅ UDP |
| **多协议单窗口标签页** | ✅ VNC/ARD/MDP/RDP 混开 | ❌ 单窗口单会话 | ✅ | ✅ | ✅ | ❌ |
| **公网中继 / 账号免组网** | ❌ 仅直连（需局域网/VPN/隧道） | ❌ 仅直连 | ✅ 内置账号穿透 | ❌ 直连（配合 Tailscale/SSH） | ✅ 公共/自建中继 | ✅ 云账号穿透 |

## 不同场景怎么选？

### 什么时候选 MyVNC？
- 你用 **Windows 主力机远程控制 Mac**（如 Mac mini / MacBook Pro），希望获得 **60–120 fps、HEVC 4:4:4 清晰代码文字、物理屏隐私黑屏、虚拟主屏自动归集（使用 MDP），或从资源管理器拖放上传文件（使用 ARD）**，并且不想买订阅或闭源软件。
- 你日常同时维护 **Windows（RDP）、Mac（ARD/MDP）和 Linux/KVM（VNC）** 多台机器，想用一个启动快、内存低的原生多标签客户端全部收口，且已在局域网或 WireGuard / Tailscale / ZeroTier 组网内。
- 你需要把远程桌面能力接给 **AI Agent（Claude Code 等）**，希望用同一工具的 `--mcp`（控 Mac/VNC/MDP）或 Windows `--serve-hidden`（不抢焦点的后台隐藏桌面）。

### 什么时候选其他工具更合适？
- **需要给外网家人/客户做零配置远程协助（无 VPN 组网）**：选 **RustDesk**（自带中继/自建 `hbbs`/`hbbr`）或商业远程协助工具；MyVNC 不提供公网账号与中继服务器。
- **主力客户端系统是 Linux 桌面**：选 **Remmina**（Linux 下最成熟的多协议管理器）或 **TigerVNC**；目前 MyVNC 预构建桌面客户端聚焦 Windows 与 macOS。
- **只需要在 iPhone / iPad 上控制 Mac**：选 **OpenScreens** 或 **Jump Desktop**；MyVNC 目前为桌面端应用。
- **核心诉求是 Windows 间超低延迟远程打游戏（含手柄直通）**：**Parsec** 或 **Moonlight / Sunshine** 在游戏手柄与音画同步生态上更专注；MyVNC 侧重开发、办公与清晰文字体验。
