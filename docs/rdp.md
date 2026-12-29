# RDP sessions

MyVNC can open a Microsoft Remote Desktop (RDP) session next to its VNC
sessions.

- **Windows**: embeds the system `mstscax.dll` ActiveX control in a child
  window of the app, so NLA/CredSSP, RemoteFX/H.264, audio and clipboard
  are handled by Windows itself.
- **macOS**: uses MyVNC's own RDP client in pure Go (`rdp/`), with TLS and
  CredSSP (NLA/NTLMv2). It speaks the RDP 8+ graphics pipeline
  (`MS-RDPEGFX`) with H.264 (AVC420 and AVC444), ClearCodec, RemoteFX
  Progressive and Planar. VideoToolbox decodes the H.264 and Metal draws it.
  A server without that pipeline sends the older bitmap updates, which can
  use Planar or Interleaved RLE. Remote cursors, keyboard, mouse and wheel,
  text clipboard (`cliprdr`) and dynamic resize (`MS-RDPEDISP`) work; sound
  does not. The picture is drawn on the same canvas as a VNC session.

## Use

Enter an address with the `rdp://` scheme, either in the Add computer field
or on the command line:

```
MyVNC.exe rdp://192.0.2.20
MyVNC.exe rdp://192.0.2.20:3399
MyVNC.exe office.rdp
```

Microsoft `.rdp` files (UTF-8 or UTF-16LE/BE) can also be imported from the
**Add computer** dialog (**Import .rdp…**) or exported from an RDP computer
card's context menu (**Export .rdp…**). Exported `.rdp` files never include
passwords.

The account name and password come from the connection dialog, or from
Settings → Credentials when the server has a record there. While **Remember
password** is on, a password that the server accepted is kept in the system
credential store, like a VNC one. If no password is given, the control asks
for it on Windows, and MyVNC asks on macOS.

The scheme is what selects RDP: a bare `host:3389` stays a VNC address, as
TigerVNC reads it, and VNC against an RDP port waits for a banner that never
comes. `viewer.ParseURL` validates the address first, so an unknown scheme,
a host that cannot be dialled or a port out of range is refused with a
reason before anything is saved or dialled.

### Server certificates

- **Windows**: MyVNC does not warn when the server's certificate cannot be
  verified (it sets the control's `AuthenticationLevel` to 0). Another computer
  on the way could pose as the server without you noticing. Connect only over a
  network you trust, or through a VPN.
- **macOS**: MyVNC asks about a certificate it does not know for that address.
  You can reject it, accept it once or always accept it. If the server later
  shows another certificate than the one you always accept, MyVNC refuses to
  connect.

### Tabs and keys

Each RDP session opens in its own tab, next to the other tabs
([tabs.md](tabs.md)).

**On Windows** the native control covers the window below the title bar while
the tab is shown, and receives all input, except two kinds of keys that the
keyboard hook takes first:

- **Ctrl+Alt+Shift+Q** closes that tab; the other tabs stay open.
- The tab shortcuts (with the shortcut modifiers, Ctrl+Alt by default):
  Page Down / Page Up, 1 to 9 and T. Only the left Alt counts, because the
  right one is AltGr on many layouts and types characters with Ctrl+Alt.

The mouse can always switch tabs in the title bar. Full screen does not
apply to RDP tabs on Windows: showing one leaves full screen, and a VNC tab
shown after it goes back to it.

Signing out or disconnecting on the remote side closes the tab. Any other
end leaves the tab with the error and Retry.

**On macOS** an RDP tab works like a VNC tab, with the session panel, full
screen and the same shortcuts. When the remote side ends the session, also by
signing out, that counts as a dropped connection: MyVNC reconnects if
**Reconnect when the connection drops** is on.

### Size and scale

By default the remote desktop follows the window size and the scale of this
PC. To set them by hand, right-click the computer's card and choose
**Edit…**. **Resolution** is Follow window, a common size or a custom
width and height (200 to 8192, the width even); a fixed size does not follow
the window. **Scale** is Follow this PC or 100 to 300 percent. **Scale the
picture on this PC** is for servers that ignore the scale, such as xrdp. All are
kept per computer and apply at the next connection.

On Windows a picture larger than the window is scaled down to it; smart sizing
never scales up. With **Scale the picture on this PC** the remote desktop gets
the size of the window divided by the scale, at 100%, and the control zooms the
picture up by the scale (the `ZoomLevel` property of `IMsRdpExtendedSettings`,
as mstsc's Zoom menu), so text has the size of this PC's.

## How the Windows control is hosted

`internal/win32/rdp_windows.go`:

1. `OleInitialize` on the UI thread.
2. `CoCreateInstance` of a Microsoft RDP Client Control CLSID (version 13/12/
   11/10, whichever is registered).
3. `IDispatch` automation: `Server`, `UserName`, `Domain`, `DesktopWidth` and
   `DesktopHeight` on the control itself; `RDPPort`, `AuthenticationLevel`,
   `EnableCredSspSupport`, `SmartSizing` and `ClearTextPassword` on its
   `AdvancedSettings2`; then `Connect`.
4. In-place activation through a minimal `IOleClientSite` / `IOleInPlaceSite`
   implemented with `syscall.NewCallback`, then `DoVerb(OLEIVERB_INPLACEACTIVATE)`.
5. The control's window is parented to a `STATIC` child of the main window and
   resized with `IOleInPlaceObject::SetObjectRects`. The host is raised above
   mygo's drawing surface every frame; without that the black surface covers
   the control (the "connected but black" symptom).
6. Every RDP tab owns its own control and host window. Only the shown tab's
   host is visible, fitted and raised; the others are hidden with
   `ShowWindow(SW_HIDE)` and stay connected. Hiding a host whose control
   has the keyboard focus gives the focus back to the main window, and
   showing a tab gives it to its control. `OleInitialize` runs once for the
   UI thread; the site vtables are shared, and each control has its own
   site objects. A window dialog, such as the close question, hides the
   shown control while it is open, as it would be under it.
7. A window resize changes the remote desktop size through
   `IMsRdpClient9::UpdateSessionDisplaySettings` (desktop and physical size,
   orientation 0, DPI scale factors), debounced 250 ms after the size settles.
   Each tab has its own timer, and only the shown tab follows the window; a
   hidden tab takes the new size when it is shown again.
   SmartSizing stays on as a fallback for servers without dynamic resize; it
   only scales a desktop larger than the window down. xrdp ignores both the
   resize and the scale factor.
8. An event sink (`internal/win32/rdpevents_windows.go`) reports the control's
   events. After `OnLoginComplete` MyVNC keeps the account and the password,
   `OnLogonError` goes to the log, and `OnDisconnected` closes the tab or shows
   the error.
