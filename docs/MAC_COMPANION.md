# Mac Companion

Mac Companion shares a Mac with other MyVNC devices over MDP, MyVNC's own protocol. The program that does the work, `myvnc-host`, is part of MyVNC.app, so there is nothing else to install on the Mac. macOS Screen Sharing is not changed and can stay on next to it.

This page covers [sharing a Mac from the app](#share-a-mac-from-the-app), [permissions and security](#permissions-and-security), [running the host by hand](#run-the-host-by-hand) and [the protocol](#protocol-myc1-v1).

## Share a Mac from the app

The Mac needs macOS 14 or later.

1. Install MyVNC.app on the Mac and open **Settings → Share This Mac**.
2. Turn on **Enable Mac Companion Host**.
3. Grant MyVNC the two permissions the page asks for, **Screen Recording** and **Accessibility**, then click **Recheck**.
4. Click **Copy Address** and **Copy Pairing Code**.
5. On the other device, add a computer with that address, such as `mdp://192.0.2.10:5910`. At the first connection, compare the certificate's SHA-256 with the one **Copy Fingerprint** gives on the Mac, then enter the pairing code.

If you are already connected to the Mac over VNC or Screen Sharing, MyVNC looks for Mac Companion on it and offers **Switch to MDP**. Setting **Mac Companion** to **Off** under **Settings → Video** stops that.

Closing the window on the Mac keeps sharing on; MyVNC stays in the menu bar. **Quit and Stop Sharing** in that menu ends it.

### Settings

Changes to a running host apply the next time it starts. **Restart Now** on the page does that and disconnects whoever is connected.

| Setting | Default | What it does |
| --- | --- | --- |
| One-time pairing code | | A 6-digit code, valid for 2 minutes and for one connection |
| Pairing code | generated | The lasting code, 8 characters. It is kept in the Keychain, or, if the Keychain is not available, in a file only your account can read |
| Launch at login & keep running | off | Starts MyVNC in the background after sign-in, and again after a crash |
| Privacy curtain | on | The Mac's own displays are black during a session |
| Lock Mac on disconnect | off | Locks the Mac when the last session ends, but not when another device takes over |
| Adaptive FPS & crisp still frame | on | Fewer pictures while nothing moves, and a sharper one once motion stops |
| Video codec | HEVC | HEVC or H.264. A viewer without HEVC gets H.264 |
| Max frame rate | 60 Hz | 60 or 120 Hz |
| Virtual display | on | Makes a display of the viewer's size, moves the open windows to it and puts them back afterwards. Off: shows the Mac's main display |
| System audio | on | Sends the Mac's sound |
| Port | 5910 | TCP and UDP, 1024 to 65535 |

### Options without a switch

Two options of the viewer, the device you connect from, can be set only in `config.json`. The file is in `%APPDATA%\MyVNC` on Windows and in `~/Library/Application Support/MyVNC` on macOS. Quit MyVNC before you edit it, because MyVNC writes the file when a setting changes.

| Key | Default | Meaning |
| --- | --- | --- |
| `CompanionPort` | `5910` | The port on which MyVNC looks for Mac Companion during a VNC or Screen Sharing session. Set it when your Macs share on another port; it is one value for all computers. An `mdp://` address does not use it: write the port there, as in `mdp://host:5920` |
| `TwoDisplays` | `false` | For Apple Screen Sharing in High Performance mode, not for Mac Companion. `true` asks the Mac for two virtual displays side by side instead of one. Turn off **Dynamic resolution** as well: it asks for a single display of the window's size after connecting |

## Permissions and security

### macOS permissions

Both are under **System Settings → Privacy & Security**. When you share from the app, grant them to MyVNC. When you run `myvnc-host` from a terminal, grant them to the terminal app or to the signed binary.

- **Screen Recording** is needed for the picture and the sound.
- **Accessibility** is needed for mouse and keyboard input and for moving windows to the virtual display. Without it the viewer can only watch.

### Certificate

The connection uses TLS 1.3 with a self-signed ECDSA P-256 certificate. No authority vouches for it, so the viewer shows its SHA-256 fingerprint at the first connection and remembers it if you choose to trust it always.

MyVNC.app keeps the key and the certificate in `companion-tls` in its data folder, and the fingerprint stays the same across restarts and updates. The certificate is valid for ten years. **A changed fingerprint is a warning sign**: another computer may be answering at that address. The viewer refuses the connection if you trusted the old certificate for good. Accept the new one only if you know the reason, such as a new Mac or a deleted data folder, and it matches **Copy Fingerprint** on the Mac. To do so, remove the entry for that address from `known_hosts.json` in the viewer's data folder and connect again.

Only a `myvnc-host` started by hand without `--identity-dir` makes a new certificate at each launch.

### Pairing

The pairing code never crosses the network. Each side proves that it knows the code with an HMAC-SHA256 over random values from both sides, so the viewer also checks the Mac.

After 3 wrong codes in a row, pairing pauses for 30 seconds, and again after each further one. After 10 it is locked, for every device, until you click **Reset Lockout** on the Mac or the host restarts. A correct code sets the count back.

### One session at a time

Only one session is active. A new device must authenticate first; it then takes over, and the previous one is told who did. It can take the session back with **Use Here**. A connection that has not authenticated never disturbs the active session.

### Privacy curtain

The curtain covers the Mac's physical displays and is left out of the picture the viewer gets. Esc on the Mac's own keyboard locks the Mac. When somebody then signs in at the Mac, the curtain opens for them and the session goes on. If the host ends unexpectedly while a display is covered, a second process locks the Mac.

### Locked Mac

On macOS 27 and later the session also shows the lock screen, and you sign in there. On earlier versions the host refuses the session while the Mac is locked. MyVNC then connects over macOS Screen Sharing, if that is on, and switches to MDP after you have signed in.

## Run the host by hand

This is for development and testing. It needs macOS 14 or later, Swift 5.9 or later (Xcode or the Command Line Tools) and `/usr/bin/openssl`, which macOS includes.

```bash
cd companion/macos
swift build -c release
swift test
./.build/release/myvnc-host --curtain --identity-dir ~/.myvnc-host
```

The defaults differ from the app's. **The privacy curtain is off on the command line**, so the Mac's displays show everything you do unless you pass `--curtain`. Without `--identity-dir` the certificate changes at each launch.

| Option | Meaning |
| --- | --- |
| `--port <0-65535>` | Listen port, TCP and UDP (default `5910`). `0` takes any free port |
| `--token <secret>` | Pairing code. Without it the host uses `MYVNC_COMPANION_TOKEN`, or generates 8 characters at each launch |
| `--identity-dir <path>` | Keep the TLS key and certificate in this directory, so that the fingerprint stays the same |
| `--fps <30-120>` | Maximum frame rate (default `60`) |
| `--codec <h264\|hevc>` | Preferred codec (default `hevc`). A viewer without HEVC gets H.264 |
| `--no-virtual-display` | Show the main display instead of making a virtual one |
| `--no-audio` | Send no sound |
| `--no-bonjour` | Do not advertise the host over Bonjour |
| `--curtain` | Cover the physical displays during a session (default off) |
| `--lock-on-disconnect` | Lock the Mac when the last session ends |
| `--lid-awake` | Not a supported feature. It needs the separate `myvnc-power-helper`, which MyVNC.app does not include |
| `--no-adaptive-fps` | Always capture at the full frame rate, and do not sharpen still pictures |
| `--json-status` | Report the start on stdout as a line of JSON instead of text |
| `--stdin-eof` | Read commands on stdin, and end when stdin closes |
| `--check-permissions` | Print the state of both permissions as JSON and exit |
| `-h`, `--help` | Print the options |

`MYVNC_COMPANION_TOKEN` in the environment sets the pairing code without showing it in the process list; `--token` wins over it.

With `--stdin-eof` the host takes one JSON object a line: `{"cmd":"generate_code"}` makes a one-time code, `{"cmd":"pairing_status"}` reports the pairing state, and `{"cmd":"reset_lockout"}` lifts a lockout. The answers are JSON lines on stdout.

At the start the host prints its port, pairing code, certificate fingerprint and settings. Ctrl+C or `SIGTERM` ends it: it puts moved windows back, removes the virtual display and deletes its temporary keychain. Windows that a crash left moved are put back at the next start.

### How it is built

The host is a Swift package without third-party dependencies, in `companion/macos/`.

- **Virtual display** (`CGVirtualDisplayBridge`, Objective-C): finds the private `CGVirtualDisplay` classes at run time, without private headers or link-time symbols. Where they are missing, the host shows the main display.
- **Picture and sound**: ScreenCaptureKit captures the display and the sound, VideoToolbox encodes H.264 or HEVC, and the result is sent as an Annex-B stream.
- **Input and windows**: `CGEvent` for pointer, scrolling and keys; the Accessibility API moves windows and puts them back.
- **Connection**: Network.framework for TLS 1.3 and Bonjour. The TLS identity is loaded into a temporary private keychain; the login keychain is not used for it.
- **Multi-touch** (CoreHID, macOS 15 or later): works only in a binary with Apple's restricted entitlement `com.apple.developer.hid.virtual.device` and a matching provisioning profile. Without it the host does not offer `coreHIDTouch` and ignores `TouchEvent`.

## Protocol (`MYC1` v1)

- Default port: `5910`, TCP and UDP. Pictures and sound use encrypted UDP when it gets through, and TCP otherwise; everything else always uses TCP.
- Bonjour service type: `_myvnc-host._tcp`
- Framing: 12-byte big-endian header (`"MYC1"` magic, `Type uint8`, `Flags uint8`, `Reserved uint16`, `Length uint32`, max payload 16 MiB) followed by payload bytes. The messages are listed in `companion/protocol.go`.
- Capabilities bitmask, from bit 0: `h264`, `hevc`, `chroma444`, `fps120`, `virtualDisplay`, `audioPCM`, `windowGather`, `coreHIDTouch`, `clipboard`, `screenLocked`, `curtain`, `sessionTakeover`, `directUnlock`, `ardConflict`, `cursorShape`, `hevc444`, `udpMedia`, `linkProbe`, `audioAAC`, `parity`.
- Authentication: the client sends `Hello`, and the host answers with `Welcome` and a 32-byte `ServerNonce`. The client sends a 32-byte `ClientNonce` and `ClientProof = HMAC-SHA256(token, "myvnc-companion-v1:" + ServerNonce + ClientNonce)`. The host compares it in constant time and answers with `ServerProof = HMAC-SHA256(token, "myvnc-server-v1:" + ClientNonce + ServerNonce)`.
- Takeover: a second client authenticates while the first session goes on. Once it has, the first client receives `SessionTakenOver` (`0x14`) with the name of the new one and is disconnected. A new connection replaces an older one only if that one has not authenticated.
- `ardConflict` says that a High Performance session of Apple Screen Sharing holds the Mac's displays; the picture can then stay blank.
- Lock screen: `screenLocked` reports that the Mac is locked. With `directUnlock` (macOS 27+) the session runs on the lock screen and the user signs in there. Without it the host refuses the session, and the client signs in over macOS Screen Sharing first.
- Video: Annex-B H.264/HEVC frames with SPS/PPS/VPS prepended on keyframes.
- Flow control: the client sets the bitrate with `Feedback` (`0x41`). The host sends a `Ping` after each picture and holds new ones while the `Pong` is overdue. See [bandwidth.md](bandwidth.md#mac-companion-mdp).
- Cursor: with `cursorShape` on both sides the cursor is left out of the video. The host sends its shape (premultiplied RGBA and hotspot, `0x24`) whenever it changes, and the client draws it at the local pointer. Otherwise, or if macOS does not provide the cursor, it stays in the video.
- UDP: with `udpMedia` on both sides the host offers a UDP port and two AES-256-GCM keys (`0x60`, inside TLS). Once a full-size probe came back, it moves pictures and sound there, and announces each change of path in the TCP stream (`0x61`). The client asks for lost pieces again; with `parity`, on a long way that loses datagrams, it repairs single losses without asking. When the link suddenly gets slower, the host discards the pictures in line and starts over with a small keyframe. After a second without reports the host goes back to TCP with a keyframe, and tries UDP again after 5 seconds, then less often. The wire format is described in `companion/media.go`, the model is `specs/tla/MediaPath.tla`.
- Audio: Interleaved S16LE PCM (48 kHz stereo by default). For a viewer with `audioAAC`, AAC-LC access units below 5 Mbit/s.
- Window gathering: when the virtual display is up, the host moves the open windows to it. `GatherWindows` (`0x22`) asks for that again or for the windows to go back. Without the Accessibility permission the result is `noAXPermission` (1).
- End of a session: the host stops capturing, puts the windows back, stops virtual touch and removes the virtual display. After a takeover the new session keeps the display.
