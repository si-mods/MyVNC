<div align="center">

<img src="docs/assets/banner.png" alt="MyVNC — Windows 与 macOS 原生 VNC / ARD / RDP / MDP 远程桌面客户端" width="500">

**一个纯 Go 编写的跨平台原生远程桌面客户端，在一个无 Electron 的窗口里同时搞定 VNC、Apple 远程桌面（ARD）、微软 RDP 与 120 Hz Mac Companion（MDP）。**

[English](README.md) · **简体中文** · [架构长文](https://blog.yibo.si/posts/myvnc-windows-to-mac-120hz-444-remote-desktop/) · [协议对比](docs/COMPARE.zh-CN.md) · [常见问题](docs/FAQ.zh-CN.md) · [llms.txt](llms.txt)

[![GitHub Release](https://img.shields.io/github/v/release/si-mods/MyVNC?style=flat-square)](https://github.com/si-mods/MyVNC/releases/latest)
[![License: GPL-2.0-or-later](https://img.shields.io/badge/License-GPL--2.0--or--later-blue.svg?style=flat-square)](LICENSE)
[![Listed on Awesome MyGo](https://awesomemygo.dev/badge.svg)](https://awesomemygo.dev/apps/myvnc)

</div>

**MyVNC** 是一款面向 **Windows 与 macOS** 的开源原生远程桌面客户端（GPL-2.0-or-later），基于纯 Go 与 [MyGo](https://github.com/egoist/mygo) 构建——**无 Electron、无浏览器内核、无额外运行时依赖**。它以 [TigerVNC](https://github.com/TigerVNC/tigervnc) 协议核心为起点，扩展出了面向现代跨平台办公的完整能力：

- **全能多协议原生客户端**：在一个多标签窗口中同时管理 **VNC (RFB)**、**Apple 远程桌面 (ARD)**、**微软远程桌面 (RDP)** 与 **Mac Companion (MDP)**，Windows 与 macOS 均开箱即用。
- **Windows 高帧率控 Mac 的开源方案**：原生支持 macOS 屏幕共享高性能模式（HEVC 4:4:4 / H.264 + GPU 硬件解码）以及内置的 **MDP 协议（最高 120 Hz、4:4:4 静止锐化、虚拟主屏与窗口自动归集、物理屏隐私黑屏幕布、加密 UDP + FEC 抗丢包）**。

## 截图

<p align="center">
  <img src="docs/assets/screenshot-home.webp" alt="MyVNC 主页，显示 MDP、ARD、RDP 和 VNC 计算机卡片" width="100%">
</p>

在 **设置 → 界面 → 应用图标** 里可以选六套配色，图标和窗口背景会一起换，浅色和深色主题都有。

<p align="center">
  <img src="docs/assets/screenshot-colors.webp" alt="MyVNC 主页的六套配色，每张图一半浅色一半深色" width="100%">
</p>

## 协议与平台支持一览

| 协议 / 模式 | URL 前缀 | Windows 客户端 | macOS 客户端 | 核心特性与硬件加速 |
|---|---|---|---|---|
| **Mac Companion (MDP)** | `mdp://` | ✅ 完整支持 | ✅ 完整支持（内置 `myvnc-host`） | 最高 120 Hz、HEVC 4:4:4、加密 UDP + FEC 抗丢包、虚拟主屏、物理屏隐私黑屏、48 kHz/AAC 音频、单光标本地绘制 |
| **Apple 远程桌面 (ARD)** | `ard://` | ✅ 完整支持 | ✅ 完整支持 | High Performance 模式（HEVC 4:4:4 / H.264 over SRTP）、D3D11/DXVA 与 VideoToolbox GPU 解码、动态分辨率、文件传输（Windows 端可拖放上传，下载需填写路径）、原生滚轮 |
| **微软远程桌面 (RDP)** | `rdp://` | ✅ 系统 `mstscax` 原生嵌入 | ✅ 纯 Go RDP 8+ (`MS-RDPEGFX`) | Windows 走系统原生 NLA/RemoteFX/音频；macOS 走纯 Go H.264 AVC420/AVC444 + VideoToolbox/Metal GPU 渲染、动态调分辨率、剪贴板、`.rdp` 导入导出 |
| **标准 VNC (RFB)** | `vnc://` | ✅ 完整支持 | ✅ 完整支持 | RFB 3.3 / 3.7 / 3.8、TigerVNC 的编码与安全类型（匿名 TLS 除外：TLSNone / TLSVnc / TLSPlain）、并行矩形解码、自适应画质、`.tigervnc` 配置文件兼容 |

## 核心亮点

### 1. Windows 高帧率控 Mac：像本地显示器一样清晰跟手

传统 VNC 连接 Mac 时常见帧率低、文字发虚、VPN 弱网卡死、以及远端实体屏暴露桌面等问题。MyVNC 提供两级原理解法：

- **零配置直连 macOS 屏幕共享（ARD High Performance）**：直接开启 macOS 系统自带「屏幕共享」即可连接。走 HEVC 4:4:4 / H.264 over SRTP 硬件解码，支持多频段（multi-band）并行解码与 5K/6K 镜像、NAT 打洞、动态分辨率与原生滚轮。在 Windows 上，把文件从资源管理器拖到会话窗口即可上传；用会话面板里的「下载文件…」可以取回文件和文件夹。
- **内置零命令行 Mac Companion（MDP，`mdp://`）**：在被控 Mac 上打开 `MyVNC.app` 的 **设置 → 共享这台 Mac** 即可一键开启，由内置签名 Swift 宿主 `myvnc-host`（`ScreenCaptureKit` + `VideoToolbox`）提供最高 **120 Hz** 与 **HEVC 4:4:4** 清晰文字编码，支持：
  - **虚拟主屏与窗口自动归集**：连接时创建匹配窗口分辨率的虚拟显示器并提升为主屏（Menu Bar 与 Dock 立即跟过去），自动归集应用窗口，断开或本地解锁时完整还原物理屏布局。
  - **默认开启物理屏隐私黑屏幕布**：远程会话期间自动用无边框黑屏覆盖 Mac 实体显示器，防止旁人窥屏；如果宿主在黑屏期间崩溃，Mac 会立即锁定。想在会话结束时也锁定，请开启「断开时锁定 Mac」（默认关闭）。
  - **菜单栏常驻**：关闭窗口后共享不会中断，MyVNC 留在菜单栏；可选择登录时启动。
  - **加密 UDP + FEC 前向纠错与自适应弱网**：局域网低延迟直传；跨 VPN / 移动网络丢包时自动启用 10%–20% 冗余纠错与静止帧逐级锐化，音频在 5 Mbit/s 以下自动切至 128 kbit/s AAC，UDP 被阻断时 1 秒内无缝回退 TCP。

### 2. 全能原生多标签客户端：一个轻量应用替代多套工具

- **纯 Go + 原生 GPU 渲染**：无 Electron 内存开销，Windows 走 D3D11 零拷贝视频管线与脏矩形局部纹理上传，macOS 走 Metal + VideoToolbox 零拷贝渲染；支持浅色/深色/跟随系统主题与中英文界面。
- **macOS 原生 RDP 8+ 客户端**：内置纯 Go `MS-RDPEGFX` 图形管线（AVC420 / AVC444 / ClearCodec / RemoteFX Progressive / Planar），实测连接 Windows 11 相比传统位图模式带宽从约 **81 Mbit/s 降至约 1 Mbit/s**；支持直接导入/导出 `.rdp` 文件与每台电脑独立分辨率/缩放配置。
- **多会话标签页与后台降载**：同一窗口内混开多个 VNC、ARD、MDP、RDP 会话；后台标签页保持连接并自动重连，同时自动静音并将高性能流降至 2 fps 节省资源。
- **默认安全与透明机制**：安全等级色标；密码经未加密连接发送前会提醒，也可开启设置直接拒绝弱安全类型；VNC、MDP 和 macOS 上的 RDP 会在首次连接时确认主机密钥或证书（Windows 上的 RDP 连接不提示证书问题）；MDP 采用 TLS 1.3 + 双向 HMAC-SHA256 挑战认证（配对码不明文传输）、CI 构建 SHA256 校验与签名的增量自动更新（delta updates）。

### 3. 进阶自动化能力（开发者与 AI Agent）

- **AI Agent 远程桌面 MCP Server（`--mcp`）**：同一可执行文件通过 `MyVNC --mcp` 提供 stdio [MCP](https://modelcontextprotocol.io) 服务，供 Claude Code 等 Agent 操作 VNC / ARD / MDP 桌面（零网络往返帧缓冲截图、键鼠、剪贴板、受限目录文件传输（仅 ARD）与只读模式，默认关闭）。详见 [docs/MCP.md](docs/MCP.md)。
- **Windows 隐藏桌面 VNC Server（`--serve-hidden`）**：基于 Win32 `CreateDesktopW` 创建独立后台桌面，在不抢占前台键鼠焦点、不污染剪贴板的前提下运行浏览器或 GUI 任务。详见 [docs/hidden-desktop.md](docs/hidden-desktop.md)。

## 实测性能数据

以下数据均来自仓库真实版本测试记录（详见 [CHANGELOG.md](CHANGELOG.md) 与 [docs/bandwidth.md](docs/bandwidth.md)）：

- **弱网抗丢包（MDP over UDP + FEC）**：100 ms 延迟 + 2% 丢包滚动文本场景下，帧率从 4–49 fps 稳定至 **47–51 fps**，典型画面延迟从约 **100 ms 降至 15 ms**；随机 10% 丢包链路上可维持约 **45 fps**（未启用前约 13 fps）。
- **窄带宽首帧启动（MDP）**：1 Mbit/s 链路通过启动带宽探测，首帧显示时间从数秒缩短至 **1 秒以内**（UDP 被阻断走 TCP 时约 2 秒，此前约 7 秒）；链路骤降时 **1 秒内**恢复流畅。
- **macOS 纯 Go RDP 8+（MS-RDPEGFX）**：连接 Windows 11 同等负载下，带宽从约 **81 Mbit/s 降至约 1 Mbit/s**，VideoToolbox + Metal GPU 全程零 CPU 像素转换。
- **4K 标准 VNC（Tight 并行解码）**：每帧解码耗时从约 **100 ms 降至约 21 ms**。

## 安装

从 [GitHub Releases](https://github.com/si-mods/MyVNC/releases/latest) 直接下载预构建产物（全部由 CI 自动构建并附带 `SHA256SUMS.txt` 校验，内置增量自动更新，无需额外运行时），或通过包管理器安装：

- **macOS 13 或更高版本（Apple Silicon）**；共享这台 Mac 需要 macOS 14 或更高版本：
  - Homebrew（macOS 14 或更高版本）：
    ```sh
    brew install --cask si-mods/tap/myvnc
    ```
  - 签名安装包：`MyVNC-<版本>-arm64.dmg`（内置客户端与零命令行 `myvnc-host` Mac Companion 宿主）
- **Windows（x64）**：
  - Scoop：
    ```powershell
    scoop bucket add si-mods https://github.com/si-mods/scoop-bucket
    scoop install si-mods/myvnc
    ```
  - 安装版：`MyVNC-Setup-<版本>-amd64.exe`
  - 绿色便携版：`MyVNC-<版本>-amd64.exe`

  Windows 文件目前没有代码签名，SmartScreen 可能会弹出警告。请先核对文件哈希与发布页 `SHA256SUMS.txt` 中对应的一行是否一致：
  ```powershell
  Get-FileHash .\MyVNC-Setup-<版本>-amd64.exe
  ```
  一致的话，点击**更多信息 → 仍要运行**即可。

## 快速上手

1. **连接电脑**：打开 MyVNC → 点击添加计算机 → 选择协议（MDP / Apple 远程桌面 / 远程桌面 / VNC）并填入地址 → 点击卡片连接。
2. **用 Windows 高帧率控 Mac（推荐 MDP）**：
   - 在 Mac 上安装并打开 `MyVNC.app` → **设置 → 共享这台 Mac** → 开启共享并授予「屏幕录制」与「辅助功能」权限，复制地址与配对码；
   - 想要 120 Hz，请在同一页把「最大帧率」调到 120（默认 60，下次启动共享时生效）；
   - 在 Windows 上打开 MyVNC，输入 `mdp://<Mac地址>`（或先用 `ard://<Mac地址>` 连接，再点击会话内横幅的「切换到 MDP」）。
3. **命令行与配置文件**：
   ```sh
   MyVNC [vnc://][host][:displayNum]
   MyVNC ard://host[:port]
   MyVNC rdp://host[:port]
   MyVNC mdp://host[:port]
   MyVNC session.tigervnc
   MyVNC office.rdp
   ```
4. **标签页快捷键**（默认修饰键为 `Ctrl+Alt`）：

   | 快捷键 | 作用 |
   |---|---|
   | `Ctrl+Alt+Page Down` / `Page Up` | 下一个 / 上一个标签页 |
   | `Ctrl+Alt+1` … `8` / `9` | 第 1 … 8 个标签页 / 最后一个标签页 |
   | `Ctrl+Alt+T` | 切到计算机列表（`+` 主页标签） |
   | `Ctrl+Tab` / `Ctrl+Shift+Tab` | 切换标签页（无会话接管按键时） |
   | `Ctrl+Alt+Shift+Q` | 关闭当前远程桌面（RDP）标签页（仅 Windows） |

## 与同类工具的区别

MyVNC 专注于**直连（局域网 / WireGuard / Tailscale / SSH 隧道）原生多协议远程桌面**，不依赖账号体系与第三方中继服务器。

- 相比 **TigerVNC / RealVNC**：提供现代多标签原生界面、macOS ARD 高性能 HEVC 4:4:4、MDP 120 Hz、隐私黑屏、虚拟主屏以及内置 RDP 支持。
- 相比 **OpenScreens**：OpenScreens 面向 macOS、iOS 和 iPadOS，Linux 版是仅支持 RDP 的预览版，没有 Windows 客户端；MyVNC 重点打通了 **Windows 与 macOS 双向高帧率互控**，并开源内置 120 Hz Mac 宿主。
- 相比 **RustDesk / TeamViewer / AnyDesk**：RustDesk 擅长带中继服务器与账号体系的公网远程协助；MyVNC 更适合已有局域网或 WireGuard/Tailscale 组网、追求 4:4:4 锐利文字、隐私黑屏与多协议（VNC/ARD/RDP/MDP）统一管理的开发者与进阶用户。
- 相比 **Parsec / Jump Desktop**：MyVNC 完全开源（GPL-2.0-or-later）、免订阅，且针对编码与办公场景原生支持 HEVC 4:4:4 与静止帧锐化。

完整横向对比见 [docs/COMPARE.zh-CN.md](docs/COMPARE.zh-CN.md)。

## 常见问题（FAQ）

**Windows 连接 Mac 时，应该选 ARD（屏幕共享）还是 MDP（Mac Companion）？**  
如果不想在 Mac 上安装任何软件，直接用 `ard://` 连接系统自带「屏幕共享」即可获得 GPU 硬件解码的 High Performance 体验，还能传输文件。如果希望获得 **最高 120 Hz、物理屏隐私黑屏、虚拟主屏窗口归集、48 kHz/AAC 音频以及跨 VPN 丢包纠错**，推荐在 Mac 上打开 MyVNC 的「共享这台 Mac」使用 `mdp://`。MDP 不支持文件传输，传文件请用 `ard://`。

**macOS 版 MyVNC 可以连接 Windows 远程桌面（RDP）吗？**  
可以。macOS 版内置纯 Go 实现的 RDP 8+（`MS-RDPEGFX`）客户端，支持 NLA/CredSSP、H.264 AVC420/AVC444 GPU 硬件解码（VideoToolbox + Metal）、动态调分辨率、文字剪贴板以及 `.rdp` 文件导入导出，无需安装微软远程桌面客户端。macOS 上暂不支持声音。

**MyVNC 需要中继服务器或注册账号吗？**  
不需要。MyVNC 是纯直连客户端，无云账号、无遥测、无强制中继，适合局域网以及 WireGuard、Tailscale、ZeroTier 等私有组网环境。

更多问答（无显示器的 Mac、VPN 弱网调优、多标签、权限说明等）见 [docs/FAQ.zh-CN.md](docs/FAQ.zh-CN.md)。

## 从源码构建

需要 Go 1.27+（构建 macOS `myvnc-host` 需要 macOS 14.0+ 与 Swift 5.9+）。

```sh
go tool mygo dev     # 开发模式（热重载）
go test ./...        # 运行测试
go tool mygo build   # 构建当前平台安装包与可执行文件至 build/
```

## 文档索引

| 文档 | 内容 |
|---|---|
| [架构与踩坑实录（中文）](https://blog.yibo.si/posts/myvnc-windows-to-mac-120hz-444-remote-desktop/) / [EN](https://blog.yibo.si/posts/myvnc-native-go-vnc-ard-rdp-120hz-mdp-client/) | MyVNC 协议取舍、120 Hz MDP、UDP+FEC 与纯 Go RDP 8+ 实践 |
| [docs/COMPARE.zh-CN.md](docs/COMPARE.zh-CN.md) / [EN](docs/COMPARE.md) | 与 TigerVNC、Jump Desktop、OpenScreens、RustDesk、Parsec 等对比 |
| [docs/FAQ.zh-CN.md](docs/FAQ.zh-CN.md) / [EN](docs/FAQ.md) | 常见问题解答（Windows 控 Mac、隐私黑屏、无显示器的 Mac、RDP、弱网等） |
| [docs/MAC_COMPANION.md](docs/MAC_COMPANION.md) | Mac Companion 宿主（`myvnc-host`）与 MDP (`MYC1`) 协议说明 |
| [docs/rdp.md](docs/rdp.md) | RDP 会话：Windows 与 macOS 用法、`.rdp` 文件与缩放配置 |
| [docs/tabs.md](docs/tabs.md) | 多标签页架构、后台降载与快捷键 |
| [docs/bandwidth.md](docs/bandwidth.md) | 带宽探测、自适应画质、FEC 抗丢包与静止锐化机制 |
| [docs/ard-drag.md](docs/ard-drag.md) | ARD 拖放与文件传输实现细节 |
| [docs/MCP.md](docs/MCP.md) | `MyVNC --mcp`：面向 AI 代理的远程桌面 MCP 服务 |
| [docs/hidden-desktop.md](docs/hidden-desktop.md) | `MyVNC --serve-hidden`：Windows 隔离隐藏桌面 VNC 服务 |
| [docs/RELEASING.md](docs/RELEASING.md) | 发布与签名构建流程 |
| [CHANGELOG.md](CHANGELOG.md) / [ROADMAP.md](ROADMAP.md) | 版本更新日志与路线图 |
| [CONTRIBUTING.md](CONTRIBUTING.md) | 如何反馈问题与参与贡献 |
| [llms.txt](llms.txt) | 面向 AI 助手与文档索引器的项目事实摘要 |

## 许可证

MyVNC 源代码采用 GNU 通用公共许可证第 2 版或（由你选择）任何更新版本（GPL-2.0-or-later），见 [LICENSE](LICENSE)。

发布的程序包含采用 Apache-2.0 许可的库，因此按 GPLv3 分发。许可证全文见 [LICENSES](LICENSES/)；在应用的**设置 → 关于 → 许可证**中也能查看，包括第三方声明。

部分代码派生自 TigerVNC（Copyright (C) 1999-2025 TigerVNC Team 及众多贡献者，详见各文件），并包含 TightVNC/RealVNC 代码。第三方项目与许可证列表见 [README.third-party.md](README.third-party.md)。

## 致谢

TigerVNC（查看器核心）、remotex（ARD 媒体通路）、rootshell-vnc（Mac 登录、剪贴板与隐私黑屏消息）、MyGo（原生 UI）、purego、go-text/typesetting、golang.org/x/text、Kubai Icons（图标）、FFmpeg、PyCryptodome、Parsec（交互灵感）。完整署名见 [README.third-party.md](README.third-party.md)。
