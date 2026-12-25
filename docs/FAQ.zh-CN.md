# MyVNC 常见问题解答（FAQ）

[English](FAQ.md) · **简体中文**

## Windows 控 Mac（ARD 与 MDP）

### 1. Windows 连接 Mac 时，该用 ARD（`ard://`）还是 MDP（`mdp://`）？
如果不想在 Mac 上安装任何软件，使用 `ard://` 直连 macOS 自带「屏幕共享」即可获得 GPU 硬件解码的高性能画面、动态分辨率和拖放传文件；如果需要 **最高 120 Hz、物理屏隐私黑屏、合盖防休眠、虚拟主屏与窗口自动归集、48 kHz/AAC 音频以及跨 VPN 丢包纠错**，在 Mac 上打开 MyVNC 的 **设置 → 共享此 Mac**，使用 `mdp://` 效果更好。你也可以先通过 `ard://` 连接，MyVNC 会自动探测目标 Mac 是否开启了 MDP，并在会话内提示一键升级。

### 2. Mac 合盖（Clamshell 模式）或者没有接显示器时能远程连接吗？
可以。MDP 模式会在连接时自动创建一块匹配客户端窗口尺寸的 `CGVirtualDisplay` 虚拟显示器并提升为主屏（Menu Bar 与 Dock 会自动移动过来），即使 Mac 未接实体显示器也能满分辨率清晰显示。为了防止笔记本合盖进入睡眠，可在 Mac 端 **设置 → 共享此 Mac** 中安装可选的 `myvnc-power-helper` 守护进程（未安装时也会使用 IOKit 电源断言尽量阻止空闲休眠）。

### 3. 远程控制 Mac 时，如何避免实体屏幕暴露我正在操作的内容？
MDP 模式**默认开启物理屏隐私黑屏帘**：远程连接建立后，Mac 的所有实体显示器会自动覆盖无边框黑屏（被 `ScreenCaptureKit` 排除在采集之外，不影响远程画面）。如果在实体机旁按下 `Esc` 会锁定 Mac 而不是直接露桌面；若勾选了「断开时锁定 Mac」或宿主异常退出，Mac 也会立即锁屏保护隐私。

### 4. Mac 处于锁屏状态时能用 MDP 直接连吗？
可以。在 macOS 27 及以上版本中，MDP 支持在锁屏界面直接登录解锁；在更早的 macOS 版本上，MyVNC 会自动通过 macOS 屏幕共享（5900 端口）桥接弹出系统密码输入框，解锁后自动切回 MDP 高帧率会话，无需手动切换连接。

### 5. 为什么用 Windows 控 Mac 时，文字比普通 VNC / 串流清晰得多？
MyVNC 在 ARD High Performance 与 MDP 模式下均支持 **HEVC 4:4:4 全色度采样**（客户端 GPU 硬件支持时自动启用），避免了 4:2:0 色度压缩导致的彩色文字边缘发糊；同时 MDP 在画面静止后的约 1 秒内会逐级进行静止帧锐化（`StillRefiner`），非常适合写代码与阅读文档。

### 6. 如何把 Windows 上的文件传到 Mac，或从 Mac 下载文件？
在 ARD 会话中，直接从 Windows 资源管理器拖拽文件或整个文件夹到 MyVNC 会话窗口即可上传到 Mac 的「下载」目录；点击会话悬浮面板菜单中的「下载文件…」可从 Mac 下载文件、目录或符号链接，支持中断后按文件断点续传与同名冲突处理。

## 跨平台多协议与 RDP

### 7. macOS 端能直接连接 Windows 的远程桌面（RDP）吗？
可以。macOS 版 MyVNC 内置了纯 Go 实现的 **RDP 8+（`MS-RDPEGFX`）** 客户端，支持 TLS + CredSSP（NLA/NTLMv2）、H.264 AVC420/AVC444、ClearCodec、RemoteFX Progressive 与 Planar，通过 VideoToolbox 和 Metal 在 GPU 上完成解码和呈现，实测连接 Windows 11 带宽可从约 81 Mbit/s 降至约 1 Mbit/s，同时支持动态调整分辨率、剪贴板同步与 `.rdp` 文件导入导出。

### 8. Windows 端的 RDP 是怎么实现的？支持音频和剪贴板吗？
Windows 端直接嵌入系统原生 `mstscax.dll` 远程桌面控件，因此 NLA/CredSSP、RemoteFX/H.264、音频、双向剪贴板和动态 DPI 缩放均由 Windows 系统原生处理，并且与 VNC、ARD、MDP 共享同一个多标签窗口。按 `Ctrl+Alt+Shift+Q` 可关闭当前 RDP 标签页。

### 9. 一个窗口里同时开很多标签页会很占 CPU 或带宽吗？
不会。MyVNC 对后台标签页自动降载：后台会话保持连接并在断网时自动重连，但会自动静音，且高性能视频流会被限制到每秒最多 2 帧并降低码率上限；切回该标签页时立即恢复目标帧率并请求关键帧。

## 网络、安全与安装

### 10. 通过 WireGuard / Tailscale 跨网或移动网络连 Mac 卡顿怎么办？
升级两端 MyVNC 至最新版本并使用 `mdp://`（默认端口 `5910`，TCP + UDP）。MDP 会在首帧前探测链路带宽并自适应码率，在存在丢包的跨网路径上自动开启 10%–20% UDP 前向纠错（FEC），并在 5 Mbit/s 以下自动把音频压缩为 128 kbit/s AAC。实测 100 ms 延迟 + 2% 丢包场景下可保持 47–51 fps、典型延迟约 15 ms；如果网络环境阻断 UDP，约 1 秒内会自动切换至 TCP 继续传输。

### 11. MyVNC 需要注册账号或连到第三方服务器吗？
不需要。MyVNC 是纯直连开源客户端，无账号体系、无云端中继、无遥测数据上传。更新检查仅访问 GitHub Releases（可手动触发，采用签名校验与增量包更新）。

### 12. macOS 上首次开启「共享此 Mac」需要哪些权限？
需要在 **系统设置 → 隐私与安全性** 中为 `MyVNC` 授予两项系统权限：**屏幕录制**（用于 `ScreenCaptureKit` 捕获画面与系统音频）与 **辅助功能**（用于 `CGEvent` 键鼠输入与窗口归集/恢复）。本地局域网发现需允许本地网络权限。

### 13. MyVNC 为什么不使用 Electron？
远程桌面客户端对帧延迟、内存占用、GPU 零拷贝视频呈现、系统原生键鼠钩子和多会话并发响应非常敏感。使用纯 Go + MyGo 直接对接 Windows D3D11/Media Foundation 与 macOS Metal/VideoToolbox，能够避免浏览器内核开销，实现单文件轻量分发与低延迟渲染。
