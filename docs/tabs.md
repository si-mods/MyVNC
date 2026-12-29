# Tabs

One MyVNC window holds several remote sessions, one per tab. VNC, ARD, MDP and
RDP tabs can be mixed. A session in the background keeps its connection, its
reconnect, its file transfers and its questions.

MyVNC does not open several main windows, show two sessions side by side, or
bring back the open tabs at the next start. The MCP server (`--mcp`) is a
separate process with its own sessions; see [MCP.md](MCP.md).

## Open and close

- Opening a computer adds a tab and shows it. When a tab for the same address
  is open already, MyVNC shows that tab and opens no second session.
- The **+** button after the last tab is the home tab: the computer cards, Add
  computer and Settings. Sessions go on while it shows.
- The tab's close button and Disconnect end the session and remove the tab.
  MyVNC asks first when that stops file transfers. The tab to the right is
  shown next, else the one to the left, else the home tab.
- Closing the window with more than one session asks first; with one session,
  only while files transfer. On a Mac that is being shared, the sessions end and
  MyVNC stays in the background.
- `MyVNC <address>` opens one tab. On a Mac a second launch hands its address
  to the running window. On Windows it starts a separate process with a window
  of its own.

## What a tab shows

A tab has the computer's name, a close button and a mark:

| Mark | Meaning |
|---|---|
| Colored dot | connected; the color is the protection of the connection |
| Gray dot | RDP on Windows, whose protection MyVNC does not know |
| Spinner | connecting or reconnecting |
| Amber alert sign | a question waits for your answer |
| Red alert sign | the connection failed; the tab shows the error and Retry |

The tooltip says the state in words. Tabs share the width of the title bar down
to a minimum; then they scroll beside the + button, also with the wheel, and
the active tab scrolls into view. There is no fixed limit on the number of
tabs. With no tab open the title bar shows the app's name.

In full screen the title bar is hidden, and the session panel lists the tabs at
its top. Switching between sessions keeps full screen. The home tab, a tab
without a session and an RDP tab on Windows leave it; the next tab with a
session goes back to it while the setting is on.

## Lost connections

- A session that the server ends without an error closes its tab.
- After a dropped connection a tab reconnects by itself when automatic reconnect
  is on: 8 tries, the first after 1 second, then with longer waits up to 30
  seconds. It does so in the background too. Full screen stays until it gives up.
- An RDP tab on Windows does not reconnect by itself. It shows the error and
  Retry. See [rdp.md](rdp.md).
- A tab keeps its own password for the reconnect. Another computer's tab never
  gets it.

## Input goes to the active tab

- **Keyboard and pointer.** Only the active tab gets them. A tab change releases
  the keys and buttons still held in the session left behind. The new session's
  lock keys are brought in line with this computer's.
- **Clipboard.** Local text goes to the active tab only, and to a tab as it is
  shown. Text from a server in the background is ignored, so it does not replace
  what you copied.
- **Dropped files.** On Windows, files dropped on the window go to the active
  tab, if it is an ARD session that can copy files.
- **Released keyboard.** Whether you released the keyboard grab is kept per tab.

## Background tabs

A background session stays connected and keeps reading from the server.

- It is not drawn, and its sound is muted.
- An ARD High Performance session shows at most 2 pictures a second and asks the
  Mac for at most 2000 kbit/s. A lower limit that is already in force stays.
- An MDP session also shows at most 2 pictures a second. Its bitrate is not
  lowered.
- A standard VNC session keeps its normal updates.
- The remote desktop of a background tab does not follow the window size.

When the tab is shown again, the limits go, High Performance and MDP ask for a
keyframe, and the remote desktop takes the window's size at once if dynamic
resolution is on. A tab saves its picture for the home page when it goes to the
background and when its session ends.

## Questions and file transfers

A sign-in, certificate or other question of a background tab does not open over
the session you work in. The tab gets the amber sign, and the question opens
when you show the tab.

Each tab has its own list of file transfers, which its session panel shows. An
interrupted transfer goes on after that tab's reconnect. When a transfer of a
background tab ends, a message says so. See [ard-drag.md](ard-drag.md).

## Settings are shared

There is one set of settings for all tabs. A switch in the session panel, such
as Scaling, Dynamic resolution, Show stats or the clipboard switches, changes
every open session.

This includes **View only**. It is not kept per tab: turning it off in one
session makes every open session controllable.

## Shortcuts

The modifiers are the shortcut modifiers, Ctrl+Alt by default.

| Keys | Action |
|---|---|
| modifiers + Page Down | next tab |
| modifiers + Page Up | previous tab |
| modifiers + 1 to 8 | tab 1 to 8 |
| modifiers + 9 | last tab |
| modifiers + T | home tab |
| Ctrl+Tab, Ctrl+Shift+Tab | next or previous tab, where the remote session does not take the keys, such as on the home tab |
| Ctrl+Alt+Shift+Q | close the tab, in RDP tabs on Windows only |

Next and previous count the home tab as the one after the last tab, and wrap
around. With the modifiers still held, Page Down pressed again goes on switching.

In an RDP tab on Windows the tab shortcuts need exactly the shortcut modifiers,
and only the left Alt counts: the right Alt is AltGr on many layouts, which
types characters with Ctrl+Alt.

## In the code

- `tab.go`: the `tab` type (one connection with its session or RDP control,
  input, questions and transfers), `activate`, `leave`, `closeTab` and the
  shortcuts. `app` in `main.go` holds the window, the settings and the list of
  tabs; `active` is nil on the home tab.
- `connect.go`: opening, connecting and reconnecting. Callbacks of a session
  check that it is still the tab's.
- `views.go` and `session_view.go`: the tab strip, the page of the active tab
  and the session panel. `input.go`: keyboard and pointer.
- `viewer.Session.SetBackground` and `SetMuted`: the background limits.
- `tabs_test.go`: tests against `internal/fakerfb` servers. Switching between
  two RDP tabs with real Windows servers needs a test by hand.
