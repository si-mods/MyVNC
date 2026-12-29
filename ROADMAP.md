# Roadmap

What is planned after 1.0, and the limits known today. There are no dates. For what
each version brought, see [CHANGELOG.md](CHANGELOG.md). Report bugs and ideas as
[GitHub issues](https://github.com/si-mods/MyVNC/issues).

## Plans

- **Drag files from the Mac to Windows.** Over ARD you can drop files from Windows
  Explorer onto the session, and download a file or folder through the session panel.
  Dragging a file out of the Mac's screen does not work yet. See
  [docs/ard-drag.md](docs/ard-drag.md#mac---windows-drop).
- **Signed Windows builds.** The build can sign, but there is no certificate yet, so
  SmartScreen warns. The macOS app is signed and notarized.
- **A separate Mac desktop for agents over VNC.** The MCP server would sign in as
  another macOS user, away from the pointer and keyboard of the person at the Mac. This
  is not confirmed to work. See [docs/MCP.md](docs/MCP.md#input-and-isolation).

## Known limits

- **Platforms.** Releases are built for Windows on amd64 and macOS on Apple silicon.
- **File transfer** works over ARD only. An interrupted file starts again from its
  first byte. An upload cannot replace a file: the Mac stores it as "name 2.ext". See
  [docs/ard-drag.md](docs/ard-drag.md).
- **RDP on Windows** does not warn when the server's certificate cannot be verified, and
  has no full screen. **RDP on a Mac** has no sound. See [docs/rdp.md](docs/rdp.md).
- **View only** is one setting for all open sessions. See [docs/tabs.md](docs/tabs.md).
- **ARD keyboard.** macOS drops the first key of a new session.
- **ARD High Performance.** When this computer cannot decode fast enough, MyVNC asks the
  Mac for 30 pictures a second. That the Mac follows this is not verified. On Windows,
  pictures that cannot go to the screen as a shared texture are copied back from the
  GPU, and decoding waits for that copy.
- **VNC password sign-in to a Mac** needs the separate VNC password that is set on the
  Mac. A successful sign-in this way is not verified.
- **Touch input** was tested with simulated touches only, not on a touch screen.
- **Tests** of HEVC and of GPU decoding skip themselves on a computer without such a
  decoder. The run summary in CI lists the skipped tests.
