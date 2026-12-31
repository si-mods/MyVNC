# Changelog

Each release needs its own `## <version>` section below: `mygo build` takes the update notes
from it and fails when the file exists but has no section for the version in `mygo.json`.

## 1.1.1

- The app icon is now violet, pink and yellow, on shortcuts, in the installer and in Finder too. A new installation also starts with the window background that goes with it.
- If MyVNC still shows the pink icon in its window after the update, choose Berry under Settings → Interface → App icon. Pink is still there, as Candy.

## 1.1.0

This release is called Gummy, after its new icon.

- New icon: three soft shapes, one inside the other, in place of the plain ring. It is also in the menu bar of a Mac that shares its screen.
- New: Settings → Interface → App icon has six colors. The icon in the window, on the taskbar and in the Dock changes at once, and the background of the windows goes with it, in light and dark. Shortcuts and Finder keep the pink icon.
- New font: MyVNC now shows its text in Noob Sans, in English and Chinese, on Windows and on a Mac. The download is about 5 MB larger for it.
- Settings are easier to scan: what belongs together is in one group, and rarely used options are under Advanced.
- The two-tone icons have brighter colors, and corners, menus and dialogs look and move the same way everywhere.
- The buttons of the sign-in and pairing questions say "Sign in" and "Pair" instead of "OK".

## 1.0.1

- Fixed: on a Mac, a Control-click reached the remote computer as a right click. It is now Ctrl and a left click, so selecting several items in Windows works, also while dragging. A real right click stays a right click.
- New: Settings → About shows the version and the licenses. The license texts and third-party notices now come with the app.
- Removed "Keep awake with lid closed" from Share This Mac: it needs a helper that the app does not include, so it had no effect.
- Settings, Video: "Video bitrate limit" and "Keyframe interval" are the new names of "H.264 kbps" and "H.264 GOP". Max fps and Keyframe interval are off in the modes that do not use them.
- On macOS 13, Share This Mac no longer shows, as it needs macOS 14. Connecting to other computers works there as before.
- Fixed: `MyVNC --help` showed nothing in a Windows terminal.

## 1.0.0

The first stable 1.0. It has everything from the four betas; these are the changes since 0.10.14.

- New look: two-tone icons, each in its own color, that move when you point at their button. Light mode is easier to read, and MyVNC follows the text size of Windows and the high-contrast setting of the system.
- Settings open in a window of their own, so a remote session stays in view beside it.
- New: choose Stable or Beta under Settings → Updates → Update channel. A beta you installed moves on to this version, and then follows Stable unless you chose Beta.
- An update that cannot start is undone: the next start brings the previous version back.
- Security questions: Enter no longer accepts an unknown certificate or host key. When a computer's identity changed, MyVNC says so and does not try again by itself.
- Passwords: turning off "Remember password" asks before it deletes the saved ones. Removing a computer also deletes its passwords once Undo is over.
- MyVNC keeps up to 500 saved computers. Before, it kept 50. Ctrl+Z (Cmd+Z on a Mac) brings back a computer you just removed.
- File transfers say what they wait for, and when they are done or have failed. Closing a tab or the window asks before it stops one.
- Tabs: the + button and the window buttons stay in view, and the active tab scrolls into view. Full screen stays while a session reconnects.
- Hidden Desktop and Share This Mac: changed settings wait for "Restart Now" and no longer end running apps or sessions at once.
- Fixed: on standard VNC servers every notch of the wheel also scrolled one step to the left.
- Fixed: the click that closes the session menu, and clicks on a message, also clicked on the remote computer.
- Fixed: without the Windows keyboard hook, as on a Mac, typing did not reach the remote computer until you clicked its screen.
- Fixed: `MyVNC vnc://host` on the command line failed with a file error. Parameters before an `ard://`, `rdp://` or `mdp://` address, such as `-ViewOnly`, are no longer ignored.
- Fixed: on Windows, installing a second update without restarting MyVNC in between failed with "Access is denied".
- Fixed: after too many wrong pairing codes, the button to reset the lockout never showed on the Mac.

## 1.0.0-beta.4

- MyVNC keeps up to 500 saved computers. Before, it kept 50.
- Removing a computer moves the focus to the next card. Ctrl+Z (Cmd+Z on a Mac) brings it back while the Undo message shows.
- An address that starts with a protocol, such as `rdp://`, sets the protocol of the computer.
- The shortcut that opens the session panel also closes it, and the full screen shortcut works while the panel is open.
- "Keyboard ungrabbed" says what it means. Click it to send system shortcuts to the remote computer again.
- File transfers say what they wait for, and show a spinner when the size is unknown.
- When a connection fails, the main button has the focus and Escape closes the tab.
- Settings: Scaling and Zoom are off while Dynamic resolution is on, as they have no effect then. Max fps and H.264 GOP are menus.
- MyVNC follows the high-contrast setting of the system. Most dialogs and the session panel open and close with a short animation.
- MyVNC says so when it cannot save your settings.

## 1.0.0-beta.3

- Settings open in a window of their own. Its width is fixed; drag its top or bottom edge to change its height. A remote session stays in view beside it. Close it with its close button or Escape.
- Messages and questions show in the window you are working in.
- Updates is now the last page of Settings.

## 1.0.0-beta.2

- New icons (Kubai): two-tone, each in its own color, and they move when you point at their button.
- Passwords: turning off "Remember password" asks before it deletes the saved ones. Removing a computer also deletes its passwords once Undo is over. Forget can be undone.
- Security questions: Enter no longer accepts an unknown certificate or host key. When a computer's identity changed, MyVNC says so and does not try again by itself.
- Fixed: the click that closes the session menu, and clicks on a message, also clicked on the remote computer.
- Fixed: without the Windows keyboard hook, as on a Mac, typing did not reach the remote computer until you clicked its screen.
- File transfers say when they are done or have failed. Closing a tab or the window asks before it stops one.
- Tabs: the + button and the window buttons stay in view, and the active tab scrolls into view. Full screen stays while a session reconnects.
- Hidden Desktop and Share This Mac: changed settings wait for "Restart Now" and no longer end running apps or sessions at once.
- Fixed: after too many wrong pairing codes, the button to reset the lockout never showed on the Mac.
- Dialogs fit small windows, text follows the text size of Windows, and light mode is easier to read.

## 1.0.0-beta.1

- New: choose Stable or Beta under Settings → Updates → Update channel. A beta you install follows the beta channel until you choose. After you go back to Stable, this version stays until a newer stable one is out. Versions up to 0.10.14 do not have this setting, so install the first beta by hand.
- MyVNC now runs on the 1.0 beta of its UI framework, MyGo. An update that cannot start is undone: the next start brings the previous version back.
- Fixed: on standard VNC servers every notch of the wheel also scrolled one step to the left.
- Fixed: `MyVNC vnc://host` on the command line failed with a file error. Parameters before an `ard://`, `rdp://` or `mdp://` address, such as `-ViewOnly`, are no longer ignored.
- Fixed: on Windows, installing a second update without restarting MyVNC in between failed with "Access is denied".

## 0.10.14

- Fixed: typing English letters and Chinese/Unicode text from Windows into macOS over ARD (`ard://`) no longer gets dropped when a Windows IME is enabled or after opening and closing menus or dialogs.
- Unified Windows keyboard hook, system-key grab, and IME lifecycle so remote sessions cleanly detach local IME while local dialogs keep full IME input, and direct Unicode input (`VK_PACKET` / posted `WM_CHAR`) forwards cleanly to ARD. Update MyVNC on Windows.

## 0.10.13

- Fixed: connecting over ARD (`ard://`) or VNC no longer probes Mac Companion (MDP) before connecting or asks for an MDP pairing code. MyVNC now dials the protocol you choose directly; when MDP is running on the Mac, an active VNC/ARD session still shows a calm in-session banner to switch to MDP on demand. Update MyVNC on the viewing computer.
- Simplified the Mac Companion setting to Auto (in-session switch offer) or Off; connect with `mdp://` directly when you want MDP only.

## 0.10.12

- Esc and signing in at the Mac now also brings back the Dock, the menu bar and your windows to the Mac's own display. Before, only the privacy curtain went away, and they stayed on the remote session's display. The session goes on; "Gather windows" on the viewer takes them again. Update MyVNC on the Mac.
- MDP recovers within a second when a link suddenly gets much slower, for example on a mobile network. Before, the picture could freeze for 6 to 10 seconds. Update MyVNC on both computers.
- MDP stays smooth on a link that loses up to 10% of the data at random: about 45 pictures a second instead of 13. MyVNC now tells such loss from a full link. Update MyVNC on both computers.
- Where UDP is blocked, the first MDP picture on a 1 Mbit/s link takes about 2 seconds instead of 7. Update MyVNC on both computers.
- Fixed: on a narrow link the Mac could hold small pictures back for up to 0.1 s although there was room, and the viewer then lowered the quality for nothing. Update MyVNC on the Mac.

## 0.10.11

- MDP is much smoother over a VPN or another long way that loses data. The Mac then adds a little repair data (10 to 20%), so the picture and sound no longer wait for each lost packet to be sent again. It switches itself on and off by what it measures; a local network is not affected. Update MyVNC on both computers.
- MDP keeps its bitrate below the speed measured at the start unless more arrives. Before, it could climb past a link of a few Mbit/s while little moved; the next large picture then filled the queue, and the picture lagged and turned coarse for many seconds. Update MyVNC on the viewing computer.

## 0.10.10

- MDP works on slow links. MyVNC measures the link with a short burst before the first picture and starts at the speed it carries: a 1 Mbit/s link shows the first picture in under a second instead of after several, and a fast one is at full quality in about 5 seconds. Update MyVNC on both computers.
- Fixed: on a link below about 3 Mbit/s the MDP picture could stop for good over UDP. The Mac sent faster than the link carries, and the viewer kept asking for more large pictures while one was still arriving.
- Below 8 Mbit/s a full picture of the Mac's screen is sent coarse and small first and sharpened right after.
- Below 5 Mbit/s the Mac's sound is compressed (AAC, 128 kbit/s instead of 1.5 Mbit/s). This needs MyVNC on Windows as the viewer.

## 0.10.9

- MDP stays responsive while a large picture moves. The Mac's video encoder slows down after a few seconds of work, and pictures queued up in it, each later than the one before. Now at most two are in it and only the newest waits. Beyond 2560×1440 at 60 fps the encoder favors speed, so 4K keeps close to 60 fps; the picture is a little softer while it moves. Update MyVNC on the Mac.
- When the Mac's host crashes or is killed under the privacy curtain, the Mac locks at once instead of showing its desktop. With "Lock Mac on disconnect", it also locks when MyVNC quits during a session.
- When the Mac's host ends unexpectedly, MyVNC starts it again after a second, and with longer waits if it keeps ending. Before, the Mac stayed out of reach until somebody switched sharing on again.
- Windows moved to the MDP display go back to their places also after a crash of the Mac's host, when it starts again.

## 0.10.8

- Sharing a Mac no longer fails to start when macOS briefly does not hand over the connection's certificate; MyVNC asks again. Update MyVNC on the Mac.
- MDP pictures and sound travel over encrypted UDP when the network lets it through (port 5910, the same number as before). A lost packet no longer holds up everything behind it: only the missing piece is sent again. Where UDP is blocked, or stops working, the session goes on over TCP within about a second, and tries UDP again later. Keyboard, mouse and clipboard stay on TCP. Update MyVNC on both computers; with an older version on either side everything stays on TCP.

## 0.10.7

- Closing MyVNC on a shared Mac no longer cuts off the devices connected to it. While the Mac Companion Host is on, the close button, Command-W and Command-Q only put the window away: sharing goes on, and an icon in the menu bar shows the address and brings the window back. "Quit and Stop Sharing" in its menu ends it. Without sharing, MyVNC quits as before.
- "Launch at login & keep running" starts MyVNC in the menu bar, without its window. Turning it on no longer starts a second MyVNC, which failed on the port in use and switched sharing off, and turning it off no longer ends a MyVNC started at login.
- The Mac's own displays are black during an MDP session, so nobody near the Mac sees what you do. This privacy curtain was off unless switched on in Settings → Share This Mac, and even when on it could miss the display: once the virtual display took its place on the desktop, the curtain stayed behind on the wrong one. Now it is on by default, and follows every display that moves or is plugged in.
- Esc on the Mac's keyboard locks the Mac instead of opening the desktop to whoever is there; signing in at the Mac takes the curtain away. Esc pressed in the remote session no longer counts. With "Lock Mac on disconnect", the curtain now stays until the Mac is locked. Update MyVNC on the Mac.
- Sharper text in MDP sessions. The video now carries full color detail (HEVC 4:4:4) when the graphics card of the viewing computer decodes it, so colored text and thin lines no longer blur. And when the screen stops changing, the picture sharpens step by step within about a second, instead of one large picture that a slow link had to wait for. Update MyVNC on both computers.
- When the Mac's hardware video encoder stops working, the picture no longer freezes until you reconnect: the Mac restarts the encoder, uses the software one meanwhile, and goes back to the hardware later. Update MyVNC on the Mac.

## 0.10.6

- `MyVNC --mcp` connects to MDP hosts: an agent can see and operate a Mac Companion with the same tools as a VNC or ARD session (`protocol: "mdp"`). The pairing code comes from `MYVNC_MCP_PAIRING_CODE`, and the Mac's certificate must be one you trusted in MyVNC or named by its fingerprint. When MyVNC on the Mac lacks the Accessibility permission, the input tools say so instead of reporting success.
- Fix black bars, and a wrong scale, after an MDP window was enlarged: the Mac host brought its virtual display back at the size from the start of the session. Update MyVNC on the Mac.
- Text typed into an MDP session by an agent keeps its capitals and symbols, and accented, Chinese and other characters no longer get lost. The Mac host took each character for a key and forgot Shift. Update MyVNC on the Mac.
- Fix Command shortcuts such as Command-S and Command-C doing nothing in MDP sessions after an arrow key was pressed: macOS kept the fn flag of the arrow key, and the Mac host passed it on. Update MyVNC on the Mac.
- Fix black bars and clicks in the wrong place in some new MDP sessions: macOS gave the virtual display the resolution of an earlier session. The Mac host now sets the one asked for. Update MyVNC on the Mac.

## 0.10.5

- MDP sessions adapt the video bitrate to the connection. Before, the Mac sent about 12 Mbit/s whatever the link: on a slower one, such as a VPN or weak Wi-Fi, the picture fell further and further behind, and on a fast one quality stayed below what was possible. The viewing computer now measures the delay and asks for up to 40 Mbit/s or as little as the link carries. It works with older versions on the Mac, and the bitrate limit in Settings now applies to MDP too.
- When the connection cannot keep up, the Mac skips pictures instead of queueing them, so a slow link shows fewer pictures and not old ones. The last picture before the screen stops changing always arrives. Update MyVNC on the Mac.

## 0.10.4

- Fix clicks turning into right clicks in MDP sessions: a Control key left down on the Mac by an earlier session was applied to every click. The Mac host now sends only the modifiers held in the current session and releases leftover ones when a session starts and ends. Update MyVNC on the Mac.
- Sign in to a locked Mac within MDP on macOS 27 and later, without the detour over Screen Sharing. The detour also locked the Mac again as it ended, so the password was needed twice. Update MyVNC on both computers; older macOS versions still use Screen Sharing to unlock.
- Clearer switch from Screen Sharing to MDP: the banner says what changes and whether a pairing code is needed, the switch has its own progress view, and a failed or canceled switch returns to the previous connection.
- The Dock and menu bar appear in MDP sessions again: the virtual display sometimes failed to become the Main Display, because macOS was not yet ready to arrange it. The Mac host now retries until it is. Update MyVNC on the Mac.
- The home page no longer shows a card while the Mac Companion is running. Its status, address and pairing code are in Settings → Share This Mac.
- On macOS, the window buttons are centered in the title bar, in line with the app's name and the buttons on the right.
- No more notice about windows moved to the virtual display on each MDP connection.

## 0.10.3

- Fix the double mouse pointer in MDP sessions (#157): the Mac host no longer draws the cursor into the video. It sends the cursor's shape, and MyVNC draws it at the local pointer, so there is one pointer that follows the mouse without video delay. Update MyVNC on both the Mac and the viewing computer; with an older version on either side, two pointers still appear.
- View-only MDP sessions no longer show the remote pointer, as in Screen Sharing (ARD) sessions (#157).

## 0.10.2

- Fix macOS shutdown deadlock with Mac Companion Host (#154): eliminated a deterministic main-thread deadlock when quitting MyVNC or toggling/restarting Mac Companion Host while `myvnc-host` is running (broadcast-closed `waitDone` for concurrent `Wait`/`Stop` plus `SIGTERM` → `SIGKILL` escalation on startup cancellation and early exit).
- Harden RDP & Hidden Desktop shutdown paths (#154): bounded `rdp.Client.Close()` against stalled TCP writes so closing a dead RDP session cannot block the UI thread on `writeMu`, and closed a socket-tracking race in `hiddendesktop.Server.Serve`.

## 0.10.1

- macOS MDP Main Display promotion & auto-gather (#152): virtual displays are now promoted to macOS Main Display (origin `(0, 0)`) on connect so the Menu Bar and Dock immediately move onto the remote screen, open windows are auto-gathered onto the virtual display, and both window frames and original physical display layout are restored on disconnect.
- MDP input completeness (#152): added live modifier tracking (`Command`/`Shift`/`Option`/`Control`/`CapsLock` `.flagsChanged` + held flags on key/pointer/scroll events), native double/triple-click `mouseEventClickState`, clean modifier reset on disconnect, and native mouse wheel / RFB wheel forwarding to MDP `ScrollEvent`.

## 0.10.0

- Yosei-parity macOS MDP host & multi-device takeover UX upgrades (#150):
  - **Clamshell lid-awake power helper (`myvnc-power-helper`)**: optional `SMAppService.daemon` helper (`simods.myvnc.power`) with crash-safe `pmset disablesleep` marker recovery and graceful fallback to IOKit `IOPMAssertion` when not installed.
  - **Physical display privacy curtain & lock-on-disconnect**: borderless full-screen privacy curtains on physical displays excluded from `ScreenCaptureKit` capture (`CapCurtain`, `--curtain`), plus optional automatic Mac lock when disconnecting (`--lock-on-disconnect`).
  - **macOS LaunchAgent auto-start**: start the Mac host automatically at login (`MacHostLaunchAtLogin`) using headless `--background-host` mode.
  - **Apple Screen Sharing High Performance conflict detection**: detects when `screensharingd` High Performance virtual displays are holding screens (`CapARDConflict`), surfacing a calm guidance notice in both **Settings → Share This Mac** and active sessions.
  - **Adaptive frame pacing & crisp settled keyframes**: dynamically scales capture FPS across active (up to 120 fps), idle (30 fps), and deep-idle (15 fps), restores max FPS immediately on input, and emits a single bitrate-boosted crisp keyframe after 350 ms of stillness (`--no-adaptive-fps` opt-out).
  - **6-digit one-time pairing codes, brute-force lockout & seamless multi-device takeover**: on-demand single-use 6-digit pairing codes (2-minute expiry) alongside persistent tokens, 3-failure 30 s cooldown (`pairing_cooldown:`) and 10-failure lockout (`pairing_locked:`) with one-click reset, and authenticated multi-device takeover (`CapSessionTakeover`, `MsgSessionTakenOver`) showing **Taken over by \<device\>** with a **Use Here** action and no auto-reconnect loop.

## 0.9.3

- First-principles fix for ARD ↔ MDP lock-bounce loop on clamshell & locked Macs (#148):
  - Lock-screen unlock bridge (`bridgeLockedToARD`) now forces Standard RFB (`HighPerformance=false`, `DynamicResolution=false`, no ARD Virtual Display, `followWindow` suppressed) so Apple `screensharingd` no longer locks the Mac 15 seconds after handing off to MDP.
  - Added IOKit `PowerAssertionManager` (`PreventUserIdleDisplaySleep`, `PreventUserIdleSystemSleep`, and `IOPMAssertionDeclareUserActivity`) in `myvnc-host`, refreshed on remote input and 30s heartbeats so clamshell/idle Macs stay awake throughout MDP sessions.
  - Added `SCShareableContent` display-ID match polling (up to 1s) so freshly created `CGVirtualDisplay` instances are never missed in favor of a transient display, plus automatic in-place `SCStream` recovery (up to 3 retries) for transient unlocked display reconfigurations.
  - Widened initial MDP probe timeout to `1200ms` for VPN/WireGuard cold wakes, required 2 consecutive unlocked probes before auto-upgrading, and added a 45-second anti-thrash bounce guard so any unexpected post-upgrade re-lock stays calmly on ARD instead of looping.

## 0.9.2

- macOS `myvnc-host` ephemeral keychain fix: disabled macOS's default 5-minute idle and sleep auto-lock on the helper's ephemeral TLS keychain (`SecKeychainSetSettings`), disabled headless keychain UI prompts (`SecKeychainSetUserInteractionAllowed(false)`), and added silent keep-unlocked recovery so incoming MDP TLS 1.3 handshakes no longer stall with a modal keychain password prompt or fail with `-9858` after 5 minutes (#145).
- WireGuard / VPN MDP probe timeout fix: widened initial auto-upgrade probe timeout from `250ms` to `750ms`, switched background unlock and in-session MDP upgrade offer watchers to `1500ms`, and added a 1-second initial upgrade offer probe so active ARD/VNC sessions over VPN reliably display the **Upgrade to MDP** banner (#145).
- Apple Screen Sharing scrolling: a Mac that advertises Apple's `0x17` wheel event now gets one native scroll event with the full distance (horizontal and vertical fields in the right order) instead of a queue of per-pixel button clicks, so long pages scroll at full speed, reversing direction responds immediately, and **Wheel scroll lines** applies on Macs too (#144, originally #131 by @mtyf9).

## 0.9.1

- MDP (`mdp://`) custom protocol & in-session ARD upgrade prompt: renamed the custom high-speed protocol URL scheme from `companion://` to `mdp://` (MyVNC Display Protocol, Home badge `MDP`, security label `MDP · TLS 1.3`, removing the legacy `companion://` scheme). Active VNC/ARD sessions now probe for an unlocked MDP host in the background and display a calm in-session upgrade banner and session menu action (**Upgrade to MDP**) to switch seamlessly (#142).
- macOS Lock Screen detection & automatic ARD unlock bridge: `myvnc-host` now advertises `CapScreenLocked` when `CGSSessionScreenIsLocked` is active and tears down cleanly if `ScreenCaptureKit` is interrupted by locking mid-session. Connecting to a locked Mac via `mdp://` or automatic upgrade now bridges automatically to macOS Screen Sharing (port `5900`) so the macOS login password input box appears immediately, then switches back to MDP automatically once unlocked (or explains clearly if Screen Sharing is disabled). Also persists the host name on MDP computer cards, clears stale `Never` status after connecting, and forwards `myvnc-host` logs into `myvnc.log` (#141).

## 0.9.0

- Out-of-the-box macOS Companion Host (`MyVNC.app` custom protocol): `myvnc-host` is now bundled and Developer-ID signed inside `MyVNC.app/Contents/Resources/myvnc-host` with Local Network, Bonjour (`_myvnc-host._tcp`), and Screen Capture metadata. Added **Settings → Share This Mac** and a Home quick-access status card to start/stop the native `MYC1` TLS 1.3 host with zero CLI, persistent self-signed TLS identity (stable TOFU SHA-256 fingerprint across restarts), Keychain-backed pairing code (Show / Copy / Regenerate), codec/FPS/virtual-display/audio/port controls, macOS Screen Recording & Accessibility permission guidance, and automatic helper teardown on app exit (#139).
- Windows Hidden Desktop VNC server & zero-CLI GUI: added a pure-Go Windows `CreateDesktopW` isolated hidden-desktop RFB 3.8 server (`--serve-hidden` + `internal/hiddendesktop`) with `PrintWindow(PW_RENDERFULLCONTENT)` capture, `PostMessage` pointer/keyboard forwarding, and `ego(lite)` browser launch, plus **Settings → Hidden Desktop**, Home quick-access status card, Keychain/Credential Manager auto-generated password, and one-click local loopback preview (#137, #138).

## 0.8.1

- Pure-Go RDP graphics ghosting fix (macOS & cross-platform): fixed a `16×16` mixed-block accounting bug in `MS-RDPEGFX` where whole-block non-H.264 draws (`SolidFill`, `SurfaceToSurface`, `CacheToSurface`, `ClearCodec`, `Planar`, `Uncompressed`, `RemoteFX Progressive`) decremented instead of incremented the mixed-block counter, preventing subsequent H.264 updates from reverting window edges, icons, and taskbar strips to stale frames; also removed an over-strict 3 BPP cap that dropped tiny valid `ClearCodec` compressed subcodecs and preserved the prior luma picture when an `AVC444` chroma subframe fails to decode (#135).
- Optional 120 Hz Mac Companion protocol & Swift host (`myvnc-host`): added the `MYC1` TLS 1.3 + mutual HMAC-SHA256 companion protocol, `companion://` scheme, automatic ARD/VNC upgrade and fallback, uncapped 120 Hz GPU zero-copy video and 48 kHz PCM audio playback, adaptive display resize, window gather/restore action, `CoreHID` multi-touch forwarding, and the zero-dependency Apple Silicon Swift companion host (#134).

## 0.8.0

- Windows GPU zero-copy video pipeline & dirty-rectangle texture upload: Windows D3D11 now renders NV12, AVC444, and AYUV 4:4:4 video frames directly on the GPU (`UpdateVideo`) matching macOS Metal, backed by a 3-slot DXVA shared texture ring (`IDXGIKeyedMutex`), matching DXGI adapter LUID selection, duplicated NT handle lifetime safety, and partial dirty-rectangle texture uploads (`UpdateDirty`) for framebuffer updates (#132).
- Apple Remote Desktop fast first frame, codec switching & improved rate control: initial High Performance handshakes now include the opening window logical size, display density, and negotiated tile budget to eliminate the startup resize flash; added a user-selectable ARD codec setting (`auto` / `hevc` / `h264`) with one-shot automatic H.264 downgrade on HEVC software fallback; RCTL feedback now reports actual interval packet loss and smoothed jitter queue targets, with deferred startup ramp timing (#132).
- Pure-Go Remote Desktop (RDP) 8.1+ network auto-detect & heartbeat: advertises RDP 8.1+ client capabilities, `CS_MCS_MSGCHANNEL`, and early auto-detect/heartbeat support while answering RTT and bandwidth measure PDUs promptly off the decode path (#132).

## 0.7.0

- Apple Remote Desktop high-performance media & multi-band acceleration: per-SSRC reorder, sequence, NACK, feedback, and frame-loss tracking keep multi-band (4-band) streams intact across interleaved SSRCs; first NACKs now send immediately instead of waiting 200 ms, FIR triggers after unanswered PLIs, RTCP receiver reports carry the remote media SSRC, and Mirror mode negotiates multi-tile streams on 5K/6K displays. Multi-band frames now decode in parallel with `DecodeHidden` backlog draining and reusable RGBA stacks, while single-band 4:2:0 streams present directly on the GPU (`UpdateVideo` on macOS, `UpdateYUV` NV12 on Windows) (#128, #129).
- Pure-Go Remote Desktop (RDP) pipeline acceleration: tuned TCP sockets and reusable read/inbound buffers, moved ZGFX decompression off the network read goroutine onto `gfxWorker` with accurate byte and frame queue-depth accounting, lazily allocated surface backing pixels, parallelized CPU YUV-to-RGBA fallback (~3.4x–4.6x faster in 1080p/4K benchmarks), registered Windows Media Foundation H.264 decoding for pure-Go `RDPGFX`, added a Windows full-frame `UpdateYUV` fast path, and pipelined GPU `VideoFrame` handoff (#128, #129).
- Shared video decode & UI presentation: parallelized `nv12ToRGBA`, added direct `DecodeNV12` output with bounded pre-consumption HEVC 4:4:4 detection and GPU stall software fallback, reused per-AU scratch buffers in Media Foundation and VideoToolbox, cleared sticky full-frame copies after the first partial RFB update, and decoupled steady-state canvas repaints (`frameRev`) from global UI state updates (`a.rev`) (#128, #129).

## 0.6.0

- Remote Desktop graphics pipeline on macOS: the pure-Go RDP client now negotiates the RDP 8+ graphics pipeline (MS-RDPEGFX) with H.264 AVC420/AVC444, ClearCodec, RemoteFX Progressive and Planar. Whole frames replace strip-by-strip repaints, and bandwidth against a Windows 11 host dropped from about 81 Mbit/s to about 1 Mbit/s for the same workload. VideoToolbox decodes on the GPU and a Metal shader recombines AVC444 and converts color, so the CPU does no per-pixel work for H.264. Graphics decoding runs off the network read loop (#126).
- Legacy RDP bitmap updates are coalesced into one presented frame instead of many strips (#126).
- macOS: typed text reaches the Remote Desktop session again (#124).
- UI toolkit moved to mygo 1.0 (si-mods fork). Toasts now appear at the bottom center of the window (#126).

## 0.5.0

- Apple Remote Desktop file upload integrity: a file with both compressible and incompressible parts, such as a PDF, dropped on a Mac no longer arrives with the right size and wrong bytes while the transfer reports success. A chunk sent uncompressed after a trial compression stayed in the deflate window, so later compressed chunks pointed into data the Mac never inflated; the deflater is now reset after such a chunk and the zlib header goes out with the first compressed record. Verified against macOS 27.2 by SHA-256 (#121, #122).

## 0.4.2

- Visual polish, home library, and recovery UX: platform-native UI typography on macOS/Linux, Oklab gradient blending, keyboard-focusable chrome and sidebar controls, calm empty-state onboarding, live home computer search and shortcuts, protocol badges (`VNC` / `ARD` / `RDP`), visible card popover menus with 6-second Undo toast on removal, 50-server cap, 3-step connecting progress with `Esc` cancel, calm diagnostic error cards with Retry / Edit connection / Reconnect now, and server address context in authentication prompts (#119).
- Outcome-first settings and canvas-first session HUD: live summary cards in Settings, plain-language Video quality presets (`Automatic`, `Crisper text`, `Smoother`, `Low data`) with live `Custom` detection and collapsible `Advanced` controls, mid-session Settings with immediate live sync and debounced slider saves, windowed session quick-action toolbar with `View only` / `Keyboard ungrabbed` badges and dynamic shortcut hints, translucent fullscreen edge handle pill, scrollable session popover, click-through compact stats HUD, and file-transfer toast warnings with compact progress bars (#119).

## 0.4.1

- macOS VideoToolbox hardware video decoding: pure-Go VideoToolbox backend (`CGO_ENABLED=0`) for Apple Remote Desktop High Performance HEVC (4:4:4 and 4:2:0) and H.264 streams as well as standard VNC H.264, with automatic software fallback, mid-stream resolution/chroma switching, multi-threaded CoreVideo YCbCr-to-RGBA conversion, and accurate HUD chroma mode display (#117).

## 0.4.0

- Core rendering and decoding performance rewrite: zero-copy O(1) triple-buffer framebuffer swap for full-screen RFB updates, precomputed format-pair lookup tables and byte-lane shuffles for pixel conversion, O(1) open-addressed Unicode-to-keysym lookup, zero-allocation direct-to-framebuffer Raw/Hextile/ZRLE/Tight/ARD decoders, lazy on-demand MVS tile cache with 10-bit Huffman fast table, cache-blocked contiguous-write image rotation, lock-decoupled tile cache, and reusable AES-EAX record buffers (#114).
- Protocol invariant, security, and concurrency fixes: reject zero-width true-color channel formats, fix multi-band HEVC minimum DON selection and stale-timestamp handling, prevent SRTP ROC underflow at ROC 0, guard presentation clock zero rate, stream oversized rectangle payloads to prevent pre-allocation OOM, and fix `videoPipe` startup data race (#114).

## 0.3.1

- RSA-AES no-authentication support: handle RSA-AES subtype `0` (`subtypeNone`) for `RA2`, `RA2ne`, `RA2_256`, and `RAne256` servers configured with encryption and no password, skipping credential prompts and proceeding straight to `SecurityResult` (#109).
- Remote Desktop reliability and empty-password fixes: attach `IMsTscAxEvents` on Windows so failed or disconnected sessions close the embedded control and display the error reason with Retry instead of a stuck white screen; fix `VARIANT` struct alignment, `IMsRdpClientNonScriptable3` dialog parenting, initial viewport desktop sizing, per-computer username precedence, empty-password login recording, and pure-Go RDP empty-password NLA retry (#110).

## 0.3.0

- Pure-Go cross-platform Remote Desktop (RDP) client: `rdp://` sessions now work natively on macOS and Linux in addition to Windows, with X.224, TLS 1.2 (with RSA key-transport fallback), CredSSP v6 / NTLMv2, Interleaved and Planar bitmap decoding, alpha cursors, keyboard and pointer input, clipboard (`CLIPRDR`), and dynamic display resize (`DISP`). Windows keeps the system `mstscax` control by default.
- Per-computer authentication and per-kind credentials: choose an authentication mode per saved computer, keep account credentials separate from VNC-only passwords for the same address, and support ARD session selection.

## 0.2.2

- Edit full host connection settings: right-click any saved VNC, ARD, or Remote Desktop computer
  card and choose **Edit…** to change its friendly name, protocol, server address, username,
  password, and remember-password setting, matching the **Add computer** dialog. Switching the
  protocol to Remote Desktop reveals desktop resolution and scaling options dynamically.
- Address migration: changing a saved host's protocol or address preserves its card order,
  metadata, thumbnail, saved credentials (without disturbing credentials shared by another host),
  and open tab references.

## 0.2.1

- Edit and rename every saved host: right-click any VNC, ARD, or Remote Desktop computer card
  and choose **Edit…** to set or clear a friendly name. Friendly names stay intact when a VNC
  or ARD server reports a desktop name, sync open tab labels and window titles immediately, and
  are used as the default filename when exporting `.rdp` files.

## 0.2.0

- Remote Desktop `.rdp` file import and export: import `.rdp` files from the Add Computer dialog
  or pass a `.rdp` file on the command line, and export saved Remote Desktop entries from a
  computer card's context menu.
- Settings persistence fix: toggling switches and dropdowns in Settings (scaling, encoding,
  video decoding, clipboard, input, connection, and window options) now saves immediately to
  `config.json`.
- Multi-tab ARD file transfer fix: file upload and download default paths now use each tab's
  authenticated account name instead of the global form field.
- Stability and resource leak fixes across Windows RDP/COM (`rdpPutStr` BSTR and COM interface
  releases), Media Foundation (`IMFActivate` release, AV1 DXVA GPU profile matching, audio
  attribute reads), High Performance media (`RequestKeyframe` band resync, multi-NAL band
  preservation, `DONL` propagation, 48 kHz audio lag cap), and MCP server session/transfer
  cleanup and context cancellation.

## 0.1.6

- A signed and notarized macOS build ships alongside the Windows one, as
  `MyVNC-<version>-arm64.dmg` on the release page and through the in-app updater. It is
  signed with a Developer ID certificate and notarized by Apple, so Gatekeeper opens it
  without a warning.
- Tabs: one window holds several sessions, VNC, ARD and Remote Desktop mixed, one tab each in
  the title bar. Opening another computer no longer ends the session that runs; opening a
  computer that has a tab shows that tab, and the `+` tab shows the computer cards. A tab in
  the background stays connected, reconnects on its own, keeps its prompts and file transfers
  until it is shown, is muted, and drops a High Performance stream to 2 pictures a second and
  2000 kbit/s. A failed connection keeps its tab with the error, Retry and Close. Closing the
  window with more than one session asks first.
- Each Remote Desktop session has its own control; the controls of the tabs not shown are
  hidden and stay connected. Ctrl+Alt+Shift+Q closes the Remote Desktop tab shown, not every
  session.
- Tab shortcuts, with the shortcut modifiers (Ctrl+Alt by default): Page Down and Page Up for
  the next and previous tab, 1 to 8 for a tab, 9 for the last tab, T for the computer cards.
  Ctrl+Tab and Ctrl+Shift+Tab step through the tabs where no session takes the keys. No
  shortcut closes a tab. In full screen the session panel lists the tabs to switch or close
  them; the computer cards leave full screen.
- Remote Desktop: right-click a computer card and choose Edit... to fix the resolution (a
  common size or a custom one) and the scale of its desktop, per computer, or to zoom the
  picture on this PC for servers that ignore the scale, such as xrdp. The defaults still
  follow the window size and the scale of this PC. Changes apply at the next connection.
- Remote Desktop fixes: the desktop size asked for at connect is used (it went to the wrong
  object and the control took its window's); a resize sends the physical size in millimeters
  and a valid device scale factor; tooltips of the title bar show beside their buttons, where
  the session does not cover them; a session opened from the command line shows its tab.

## 0.1.5

- Credentials are managed in one place: Settings → Credentials lists each saved computer with
  its account name and whether its password is in the system credential store, and edits or
  forgets them. One record per server holds both the account name and the password, replacing
  the password-only records of earlier releases; those still work and are upgraded on the next
  successful sign-in.
- A remembered password is no longer enough on its own for a Mac's ARD DH, Apple's Mac
  authentication, MS Logon II or VeNCrypt Plain: the prompt asks for the account name before
  the first attempt, and the account name that worked is kept for the computer. This fixes
  macOS Screen Sharing refusing every connection with "Authentication failed" until the name
  was typed again.
- A remembered password the server refuses no longer deletes it. The prompt opens in the same
  connection, prefilled, instead of sending the user back to Connect.
- Remote Desktop sessions use the same store, and keep the account and password once the
  control reports it signed in.

## 0.1.4

- The executable names who made it, Super Intelligence Mods, in its version resource, where
  Explorer's Properties → Details and the uninstall list read it. The company field was empty,
  which antivirus heuristics read as an unsigned binary with no publisher behind it; Defender
  flagged the 0.1.3 build as Trojan:Win32/Bearfoos.A!ml without ever running it.
- Built on MyGo 0.9.1.

## 0.1.3

- Connection addresses are validated before anything is saved or dialled: an explicit `vnc://`,
  `ard://` or `rdp://` scheme picks the protocol (a Mac's ARD dialect is still detected on the
  wire, so a bare address reaches a Mac too), and an unknown scheme, a host that cannot be
  dialled or a port out of range is refused with a reason. A bare `host:3389` stays a VNC
  address, as TigerVNC reads it. The Add computer dialog keeps the form open on a bad address.
- Add computer asks for a protocol (VNC, Apple Remote Desktop or Remote Desktop) and an address,
  no port: the port follows the protocol, and a pasted `scheme://host:port` still wins. The
  dialog opens on the protocol last connected.
- The High Performance heartbeat no longer crashes the app when a handshake outlives its 30 s
  beat, as when the credential prompt waits for someone.
- Built on MyGo 0.9.1.

## 0.1.2

- Holding Shift, Ctrl, Alt, Win, AltGr or a lock key sends the server one press, as a real
  keyboard does, rather than one for each of Windows' key repeats. A Mac saw about 76 Cmd
  changes for one held Win key.
- Built on MyGo 0.8.3. When the system takes a press of the session handle (focus lost
  mid-press, for example), the handle neither opens the panel nor keeps a half-done drag; and
  a key press no longer moves the remote cursor to the top-left corner.
- `MyVNC.exe --shot=path` captures the window to a PNG and exits; with a server on the command
  line it waits for the session to settle first.
- 0.1.1 was never published on its own; its changes, below, come with this release.

## 0.1.1

- Settings → Updates checks for updates on demand, says when the app last checked, and turns
  the daily automatic check on or off. Before, the updater could only be reached by waiting for
  its background check.
- Import and export of `.tigervnc` files moved from the settings' title bar to a TigerVNC files
  page of their own.
- The settings have no OK button any more: a change holds as it is made, and Back (or Escape)
  returns home.

## 0.1.0

- New look: a gradient window background, cards for computers and settings, and
  light and dark palettes of its own (the Windows accent color is no longer used).
- The window draws its own title bar with minimize, maximize (with Windows 11 snap layouts)
  and close. In a windowed session it shows the computer's name, the security level and a
  button for the session panel; the remote screen sits below it. Full screen keeps the handle
  at the top edge, and Ctrl+Alt+M still opens the panel.
- Settings open as a page of the main window, with the categories in a sidebar.
- Remote Desktop sessions sit below the title bar and ask for the smaller desktop size.

## 0.0.34

- The MCP server is now off by default. Turn it on in Settings, Agent (MCP), then restart the
  MCP client. While it is off, `MyVNC.exe --mcp` exits with code 3 and a message on stderr, and
  `connect` of a running server is refused.

## 0.0.33

- New: `MyVNC.exe --mcp` runs an MCP server on stdio so an agent can see and operate a Mac
  (ARD) or VNC desktop: screenshots, mouse and keyboard, clipboard, display size and file
  transfer. It opens no window and needs no extra program. The password comes from
  `MYVNC_MCP_PASSWORD`, `MYVNC_MCP_READONLY=1` blocks every input tool, and file transfer is
  confined to `MYVNC_MCP_FILES_DIR`. The pointer and keyboard are shared with anyone using that
  Mac. See `docs/MCP.md`.

## 0.0.32

- The home view now shows the app version next to the title.

## 0.0.31

- Fixed the session panel's switches doing nothing when clicked (#73): full screen,
  dynamic resolution, view only and the three that save settings never reacted, because
  `Changed()` on the row `components.Switch` returns never reports a toggle. They now
  compare the value before and after. Thanks to @3in1sl (#74).

## 0.0.30

- Fixed High Performance freezing a few frames in: absorbing the first RTCP sender
  report locked the stream's mutex a second time, so the leg's loop deadlocked and the
  picture stopped (v0.0.28 and v0.0.29; v0.0.27 crashed earlier on a nil compound).
  A regression test now feeds a real sender report under the lock.

## 0.0.29

- High Performance now picks the offer's tiles-per-frame from the virtual display's
  area: one tile while the picture fits HEVC level 5.1's 8,912,896 luma samples,
  four above it, summing every requested display's area as the Mac counts its
  capture budget. An explicit Offer.Tiles still wins, and MYVNC_TILES_PER_FRAME
  (1..4) overrides both.
- High Performance fallback is now reported as a warning with a hint that it needs a direct
  UDP path: an SSH tunnel or a restricted network cannot carry the media, and the session
  falls back to Standard mode (the user banner's no-media note says the same). No dialer
  configuration was added: Tailscale and other virtual networks already work through the
  default system routing, and only an SSH direct-tcpip tunnel would need
  `media.StreamConfig.Dialer` injection, which the SSH tunnel cannot provide for UDP anyway.
- RCTL byte-13 receive queue target: cross-checked our 32-byte RCTL APP packet byte for
  byte against the rootshell reference's 20-byte `AppleMediaRCTLFeedback`. Conclusion: the
  two are different generations of the same report — the reference's byte 1 is the receive
  queue target in 20 ms units (their sender passes 100 ms → 5), and the 32-byte form puts
  the same slot at byte 13. Field meanings (echo timestamp, 1/1024 s clock, Q13 OWRD, packed
  receive statistics, bandwidth estimate) map one to one. Our 32-byte form is live-verified
  against a real Mac (stream stays up), so the wire format is unchanged; the byte semantics
  are now documented in `RateFeedback.Report` with the reference cross-reference. Added
  `RateFeedback.SetQueueTarget(ms)` (encodes 20 ms units into byte 13, clamped 0–255,
  default 0) and a reorder-depth metric (`reorder.Waiting`, `RateFeedback.NoteReorder`)
  from which a queue target can later be derived; neither is emitted by default. New tests
  lock the 32-byte golden layout, per-field slots and queue-target encoding.
- viewer: High Performance sessions log a heartbeat every thirty seconds —
  the video leg's datagram and SRTP tallies, pictures since the last key,
  the RCTL bandwidth estimate and the losses — so a teardown explains
  itself.
- The AVC media message 1 (0x3f2) inside an encoding-1010 rectangle now enters High Performance:
  password-only Macs that skip the 1103 exchange name their UDP ports this way instead (rootshell
  TransportSession.swift:5243). It drives the same offer flow as a kind-1 reply.

## 0.0.28

- Media UDP legs now always dial the TCP connection's peer IP literal with a pinned address
  family: `dialLeg` normalizes v4-mapped v6 peers and rejects a local/peer family mismatch,
  so no hostname is re-resolved and v4 stays with v4, v6 with v6 (matching the Swift
  reference's `remoteEndpointHost`).
- A/V presentation sync: the media legs' RTCP sender reports (PT 200) are now parsed and feed a
  presentation clock mapping RTP timestamps to wall time, so video frames get an absolute
  presentation deadline aligned with the audio playback clock. Visible as the ClockSyncs counter
  in the media stats; `Stream.PresentationClock()` or `StreamConfig.OnClock` hands the clock out.
- The video leg's RTCP receiver report now carries a report block (RFC 3550 §6.4.1): fraction
  and cumulative loss from the feedback tally, plus the LSR/DLSR pair echoed from the Mac's
  latest sender report once SR parsing feeds `RateFeedback.LastSR`.
- Apple curtain (session visibility, message type 12): the client can hide the remote session
  (Mac shows its lock screen with an optional note, trimmed to 512 bytes on a grapheme boundary)
  and restore it while keeping control, via `Client.Curtain`. Plus `rfb/apple`, a port of
  rootshell's Apple clipboard protocol: packed-scrap encode/decode (zlib at the native
  sync-flush boundary, text-flavor extraction including UTF-16), request and auto-pasteboard
  messages, `Client.SetAppleClipboard` (gated on the packed-scrap capability bit) and an
  `Options.OnAppleClipboard` callback that receives the Mac's pushed pasteboard text.
- Multiple virtual displays on a Mac over High Performance: `Displays` in
  `rfb.HighPerformance` asks `SetDisplayConfiguration` (0x1d) for up to two
  virtual displays laid out side by side (`BuildDisplayConfiguration`,
  Apple's Screen Sharing command 29 wire layout), and the new `TwoDisplays`
  setting asks for two of the window's size each.
- Apple "Mac Authentication" (security type 33): the client now negotiates the type-33
  handshake macOS Screen Sharing offers alongside type 30 — RSA1 capability request with the
  security byte bundled into the same write, RSA-PKCS1v15 exchange of a random AES session
  key, and AES-ECB encrypted credentials, following rootshell-vnc's MacAuthenticator. The
  session key is stored like the ARD DH key; the DH and SRP sub-modes remain unimplemented.
- Injectable media UDP transport: `media.StreamConfig.Dialer` (a `media.UDPDialer`) dials the
  audio and video legs instead of the host's own UDP sockets, so the High Performance media
  path can flow through an application-owned tunnel such as an SSH direct-tcpip channel.
  Nil (the default) keeps the plain UDP behavior.
- Fixed a crash on the first video packet of any single-tile High Performance stream: the
  compound depacketizer was not created until the answer named the band count, and the packet
  path dereferenced it nil. It now serves as the single-band depacketizer until the answer
  arrives.

## 0.0.27

- Gated recovery escalator: when units arrive but nothing decodes for 4 s, the encoder's
  target bitrate is cut so the recovery keyframe gets through; past 12 s of stall the
  decoder is reopened. Each level fires once per stall and the ladder resets as soon as
  pictures flow again (thresholds from rootshell's GatedRecoveryEscalator).
- Generic NACK (RFC 4585): single lost picture packets are retransmitted by the Mac instead of
  a whole keyframe, with up to three tries per packet and a keyframe request as the fallback.
  Loss recovery is now visible as the NACK counter in the media stats.
- Adaptive bitrate refinements, borrowed from the proven rootshell-vnc controller: rate cuts
  now follow only confirmed packet loss, recovery after a cut waits for 2 s of clean delivery,
  a fast-rising one-way delay counts as congestion even below the delay threshold and vetoes
  recovery while the queue is draining, and the first 5 s ramp faster so good links reach full
  quality quickly. Senders on constrained bearers can seed a lower starting estimate
  (`SetInitial`).
- Apple media-control RTP extension: frame sequence number and packet count are parsed from
  the media-control extension (version 2), LTR timestamps from flag 0x02. Frames that end
  damaged are reported once with Apple's PSFB type-6 frame-loss feedback; if loss persists
  after two unanswered PLIs in 2 s, a Full Intra Request goes out instead.
- High Performance remote audio: the Mac's system-audio stream (payload 101, 48 kHz stereo
  AAC-ELD/SBR) is depacketized — both Apple's bundled codec access units and RFC 3640 — and,
  on Windows, decoded with the Media Foundation AAC decoder MFT and played, at most a quarter
  second behind the stream. Audio is on while High Performance is active (`AudioOff` turns it
  off); on macOS there is no AAC decoder and the stream stays silent. Verified against a live
  Mac: the stream's packets arrive and authenticate; the AAC decoder itself ran on Windows only
  in unit tests.
- Compound (multi-band) High Performance streams: the answer's `tiles` count now splits the
  picture across several SSRCs, each decoded as its own bitstream and stacked into one frame.
  Verified against a live Mac: a 4-tile answer streams four interleaved SSRCs at a steady
  40 pictures/s with no packet loss over 40 s. The single-band path is unchanged.

## 0.0.26

- Automatic updates: MyVNC checks for a new version once a day and shows an update window with the release notes. Install the update, skip that version, or be reminded later.
- Updates are signed, and MyVNC installs only updates that match its built-in key.
- Delta updates download only what changed since your version.
- The app's identifier is now `simods.myvnc`. If you installed an earlier version with its
  installer, Windows may list MyVNC twice under Installed apps; the older entry can be removed
  in the registry (`HKCU\Software\Microsoft\Windows\CurrentVersion\Uninstall\dev.kyya.myvnc`).
  Install 0.0.26 by hand once; later versions update themselves.
