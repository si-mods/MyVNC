# Mac Companion Host (`myvnc-host`)

`myvnc-host` is an optional, lightweight native macOS host daemon implemented as a zero-dependency Swift Package under `companion/macos/`. It exposes the `MYC1` v1 protocol over TLS 1.3 so MyVNC clients can enjoy native Apple Silicon capture, encoding, virtual displays, audio, and window gathering without modifying macOS Screen Sharing.

## Architecture

- **CGVirtualDisplayBridge** (Objective-C): Dynamically resolves private `CGVirtualDisplay` classes at runtime (`NSClassFromString`) with no private SDK headers or link-time symbol dependencies.
- **ScreenCaptureKit + VideoToolbox**: Captures the active virtual or physical display (plus optional 48 kHz stereo system audio), encodes H.264 or HEVC in real time, and converts AVCC/HVCC NALUs to Annex-B byte streams.
- **ApplicationServices**: Injects pointer, smooth pixel scroll, and keyboard events via `CGEvent`, and optionally gathers/restores regular app windows onto the virtual display via Accessibility APIs.
- **Network.framework + Security + CryptoKit**: Advertises `_myvnc-host._tcp` via Bonjour and terminates TLS 1.3 with an ephemeral self-signed ECDSA P-256 identity.
- **CoreHID (optional, macOS 15+)**: Runtime-gated virtual multi-touch digitizer that activates only when the binary carries Apple's restricted `com.apple.developer.hid.virtual.device` entitlement.

## Requirements

- macOS 14.0+ (macOS 15.0+ for optional CoreHID multi-touch)
- Swift 5.9+ (Xcode or Command Line Tools)
- `/usr/bin/openssl` (ships with macOS)

## Build & Test

```bash
cd companion/macos
swift build -c release
swift test
```

The release binary is written to `companion/macos/.build/release/myvnc-host`.

## macOS Permissions

Grant these permissions in **System Settings → Privacy & Security** to the terminal app or signed `myvnc-host` binary:

1. **Screen Recording** (required): Enables `ScreenCaptureKit` display and system audio capture.
2. **Accessibility** (required for input and window gathering): Enables `CGEvent` injection and `AXUIElement` window gather/restore. Without Accessibility, `GatherWindows` returns status `noAXPermission (1)`.
3. **Virtual HID entitlement** (optional): Real multi-touch injection via `CoreHID` requires Apple's restricted `com.apple.developer.hid.virtual.device` entitlement and an explicit provisioning profile. When absent, `myvnc-host` safely disables the `coreHIDTouch` capability and ignores `TouchEvent` frames.

## Usage

```bash
./.build/release/myvnc-host [options]
```

Options:

- `--port <1-65535>`: listen port, TCP and UDP (default: `5910`).
- `--token <secret>`: Pairing token. When omitted, an 8-character random pairing token is generated on startup.
- `--fps <30-120>`: Maximum capture frame rate (default: `60`).
- `--codec <h264|hevc>`: Preferred video codec (default: `hevc`). Falls back to `h264` if the client does not advertise `hevc`.
- `--no-virtual-display`: Capture the physical main display instead of creating a virtual display.
- `--no-audio`: Disable `ScreenCaptureKit` system audio streaming.
- `--no-bonjour`: Disable Bonjour (`_myvnc-host._tcp`) advertisement.
- `-h`, `--help`: Show usage text.

On startup, `myvnc-host` prints the listening port, pairing token, SHA-256 certificate fingerprint, codec/FPS settings, virtual display status, audio status, and multi-touch availability. Pressing `Ctrl+C` or sending `SIGTERM` cleanly restores any gathered windows, destroys the virtual display, and deletes the temporary keychain.

## Protocol Summary (`MYC1` v1)

- Default port: `5910`, TCP and UDP. Pictures and sound use encrypted UDP when it gets through, and TCP otherwise; everything else always uses TCP.
- Bonjour service type: `_myvnc-host._tcp`
- Framing: 12-byte big-endian header (`"MYC1"` magic, `Type uint8`, `Flags uint8`, `Reserved uint16`, `Length uint32`, max payload 16 MiB) followed by payload bytes.
- Capabilities bitmask: `h264`, `hevc`, `chroma444`, `fps120`, `virtualDisplay`, `audioPCM`, `windowGather`, `coreHIDTouch`, `clipboard`, `screenLocked`, `directUnlock`, `cursorShape`, `hevc444`, `udpMedia`, `linkProbe`, `audioAAC`, `parity`.
- Lock screen: `screenLocked` reports that the Mac is locked. With `directUnlock` (macOS 27+) the session runs on the lock screen and the user signs in there. Without it the host refuses the session, and the client signs in over macOS Screen Sharing first.
- Video: Annex-B H.264/HEVC frames with SPS/PPS/VPS prepended on keyframes.
- Flow control: the client sets the bitrate with `Feedback` (`0x41`). The host sends a `Ping` after each picture and holds new ones while the `Pong` is overdue. See [bandwidth.md](bandwidth.md#mac-companion-mdp).
- Cursor: with `cursorShape` on both sides the cursor is left out of the video. The host sends its shape (premultiplied RGBA and hotspot, `0x24`) whenever it changes, and the client draws it at the local pointer. Otherwise, or if macOS does not provide the cursor, it stays in the video.
- UDP: with `udpMedia` on both sides the host offers a UDP port and two AES-256-GCM keys (`0x60`, inside TLS). Once a full-size probe came back, it moves pictures and sound there, and announces each change of path in the TCP stream (`0x61`). The client asks for lost pieces again; with `parity`, on a long way that loses datagrams, it repairs single losses without asking. When the link suddenly gets slower, the host discards the pictures in line and starts over with a small keyframe. After a second without reports the host goes back to TCP with a keyframe, and tries UDP again after 5 seconds, then less often. The wire format is described in `companion/media.go`, the model is `specs/tla/MediaPath.tla`.
- Audio: Interleaved S16LE PCM (48 kHz stereo by default). For a viewer with `audioAAC`, AAC-LC access units below 5 Mbit/s.
- Lifecycle: On client disconnect, the host stops capture, restores any windows moved by `GatherWindows`, deactivates CoreHID touch if active, and tears down the virtual display.

## Security & TOFU Model

1. **Ephemeral TLS 1.3 Identity**: Each launch generates an ECDSA P-256 self-signed X.509 certificate inside a `0700` temporary directory and private ephemeral keychain (never touching `login.keychain-db`). The SHA-256 fingerprint is printed to stdout so clients can pin/verify it using Trust-On-First-Use (TOFU).
2. **Mutual HMAC-SHA256 Challenge-Response**:
   - After exchanging `Hello` and `Welcome` (containing a 32-byte `ServerNonce`), the client sends a 32-byte `ClientNonce` and `ClientProof = HMAC-SHA256(token, "myvnc-companion-v1:" + ServerNonce + ClientNonce)`.
   - The server verifies `ClientProof` in constant time and responds with `ServerProof = HMAC-SHA256(token, "myvnc-server-v1:" + ClientNonce + ServerNonce)`.
   - Neither side ever transmits the pairing token in plaintext.
3. **Single Active Session**: Only one authenticated session may be active at a time. New connections arriving during an authenticated session are rejected; stale unauthenticated connections are replaced.
