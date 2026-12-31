# Third-party projects and licenses / 第三方项目与许可证

MyVNC's own source code is under GPL-2.0-or-later ([LICENSE](LICENSE)). The binaries include Apache-2.0 libraries and are therefore conveyed under GPLv3 ([LICENSES/GPL-3.0.txt](LICENSES/GPL-3.0.txt)). The license texts and copyright notices of everything in the app are in [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt), which ships with the app and is shown under Settings → About → Licenses.

MyVNC 自身的源代码采用 GPL-2.0-or-later（[LICENSE](LICENSE)）。二进制包包含 Apache-2.0 的库，因此按 GPLv3 分发（[LICENSES/GPL-3.0.txt](LICENSES/GPL-3.0.txt)）。应用所含全部代码的许可证文本和版权声明见 [THIRD_PARTY_NOTICES.txt](THIRD_PARTY_NOTICES.txt)，它随应用一起提供，也可以在“设置 → 关于 → 许可证”中查看。

## Code and fonts ported or derived / 移植或派生的代码与字体

| Project / 项目 | License / 许可证 | Used for / 用途 |
|---|---|---|
| [TigerVNC](https://github.com/TigerVNC/tigervnc) (incl. TightVNC/RealVNC code it contains / 含其内的 TightVNC/RealVNC 代码) | GPL-2.0-or-later | The viewer this is a port of: RFB protocol, security types, decoders, keyboard mapping, shortcut handler, gesture and touch handling, middle-button emulation, parameters, and its unit tests; ARD code written for TigerVNC on an `ard-auth-support` branch that is not in its repository / 本项目移植的查看器:RFB 协议、安全类型、解码器、键盘映射、快捷键处理、手势与触控、中键模拟、参数系统及其单元测试;在 `ard-auth-support` 分支上为 TigerVNC 编写的 ARD 代码,该分支不在其仓库中 |
| [remotex](https://github.com/aleonnet/remotex) | MIT ([LICENSES/remotex-MIT.txt](LICENSES/remotex-MIT.txt)) | ARD High Performance: media offer, reply parsing, SRTP/SRTCP, RTP depacketizer, RTCP feedback, display configuration (`rfb/ard/media`, `rfb/hp.go`) / ARD 高性能通路:媒体 offer、应答解析、SRTP/SRTCP、RTP 解包、RTCP 反馈、显示配置 |
| [rootshell-vnc](https://github.com/kitknox/rootshell-vnc) | MIT ([LICENSES/rootshell-vnc-MIT.txt](LICENSES/rootshell-vnc-MIT.txt)) | Mac login (security type 33), Apple's clipboard and curtain messages (`rfb/auth/apple33.go`, `rfb/apple`) / Mac 登录(安全类型 33)、Apple 的剪贴板与隐私幕布消息 |
| [Kubai Icons](https://icons.kubai.design) | MIT ([LICENSES/kubai-icons-MIT.txt](LICENSES/kubai-icons-MIT.txt)) | The title bar, settings, computer and session icons and their motion, in the line and duotone styles / 标题栏、设置、计算机与会话图标及其动效,采用线性与双色风格 |
| [Noob Sans](https://github.com/LVtomatoJ/noob/tree/main/app/fonts), from [Allo](https://github.com/joshpuckett/allo) and [LXGW 975 Yuan](https://github.com/lxgw/975Yuan) | OFL-1.1 ([LICENSES/NoobSans-OFL.txt](LICENSES/NoobSans-OFL.txt)) | The app's font (`fonts`), converted from WOFF2 to TrueType / 应用界面字体（`fonts`），由 WOFF2 转为 TrueType 格式 |
| X.Org | MIT-style / MIT 风格 ([x11-keysyms.txt](LICENSES/x11-keysyms.txt), [xf86-input-evdev.txt](LICENSES/xf86-input-evdev.txt)) | By way of TigerVNC: the keysym tables (`viewer/keymap`) and the middle-button emulation (`viewer/emulatemb`) / 经由 TigerVNC:键盘符号表与中键模拟 |

## Libraries linked into the app / 链接进应用的库

`go run ./tools/notices` finds these with `go list -deps` for Windows and macOS and writes THIRD_PARTY_NOTICES.txt; a test fails when a linked module is missing there or here. golang.org/x/net is in the Windows app only.

`go run ./tools/notices` 用 `go list -deps` 按 Windows 和 macOS 找出这些库，并写入 THIRD_PARTY_NOTICES.txt；两处缺少任何一个已链接的模块，测试都会失败。golang.org/x/net 只用于 Windows 版。

| Project / 项目 | License / 许可证 |
|---|---|
| [Go](https://go.dev) standard library and runtime / 标准库与运行时 | BSD-3-Clause |
| [MyGo](https://github.com/egoist/mygo) | MIT; its shader compiler, from Ebitengine, Apache-2.0 / MIT;其着色器编译器来自 Ebitengine,Apache-2.0 |
| [purego](https://github.com/ebitengine/purego) | Apache-2.0 |
| [Kubai Icons for MyGo](https://pkg.go.dev/github.com/kubai087/kubai-icons/packages/mygo) | MIT; glyph outlines from the Go fonts, BSD-3-Clause / MIT;字形轮廓来自 Go 字体,BSD-3-Clause |
| [MCP Go SDK](https://github.com/modelcontextprotocol/go-sdk) | Apache-2.0, older parts MIT / Apache-2.0,较早的部分为 MIT |
| [jsonschema-go](https://github.com/google/jsonschema-go) | MIT |
| [asm](https://github.com/segmentio/asm) | MIT |
| [encoding](https://github.com/segmentio/encoding) | MIT |
| [uritemplate](https://pkg.go.dev/github.com/yosida95/uritemplate/v3) | BSD-3-Clause |
| [go-text/typesetting](https://github.com/go-text/typesetting) | Unlicense or BSD-3-Clause / Unlicense 或 BSD-3-Clause |
| [golang.org/x/net](https://pkg.go.dev/golang.org/x/net) | BSD-3-Clause |
| [golang.org/x/oauth2](https://pkg.go.dev/golang.org/x/oauth2) | BSD-3-Clause |
| [golang.org/x/sync](https://pkg.go.dev/golang.org/x/sync) | BSD-3-Clause |
| [golang.org/x/sys](https://pkg.go.dev/golang.org/x/sys) | BSD-3-Clause |
| [golang.org/x/text](https://pkg.go.dev/golang.org/x/text) | BSD-3-Clause |
| [golang.org/x/time](https://pkg.go.dev/golang.org/x/time) | BSD-3-Clause |

## References only (no code taken) / 仅作参考(未取用代码)

| Project / 项目 | License / 许可证 | Used for / 用途 |
|---|---|---|
| [noVNC-ARD](https://github.com/peetinc/noVNC-ARD) | MPL-2.0 | Comparing the ARD High Performance message sequence and offer template / 对照 ARD 高性能消息序列与 offer 模板 |
| [noVNC](https://github.com/novnc/noVNC) | MPL-2.0 | Behaviour comparisons (gesture angles) / 行为对照(手势角度) |
| [FFmpeg](https://ffmpeg.org) | LGPL-2.1+ | Reference decoding of a recorded Mac HEVC 4:4:4 stream for test expectations / 解码录制的 Mac HEVC 4:4:4 流,作为测试期望的参照 |
| [PyCryptodome](https://www.pycryptodome.org) | BSD-2-Clause / Public Domain | Generating known-answer test vectors / 生成已知答案测试向量 |
| [Parsec](https://parsec.app) | proprietary / 专有 | UX inspiration only / 仅作交互灵感 |

Specifications / 规范: RFB (RFC 6143), SRTP (RFC 3711, RFC 6188),
RTP/AVPF (RFC 4585), RTP payload for H.264 (RFC 6184) and HEVC (RFC 7798),
EAX mode (Bellare, Rogaway, Wagner).
