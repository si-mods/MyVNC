# Bandwidth

What MyVNC measures, chooses and caches, and what a server must do for the
parts a viewer cannot control.

## Link policy

`rfb/autoselect.go` estimates throughput at the end of every update. It
also times a Fence round trip about once a second and keeps a smoothed
RTT and jitter. The JPEG quality tier is the lower of the throughput
tier and a cap from the link state:

| Link state | RTT | Jitter | Quality cap |
|---|---:|---:|---:|
| good | <120 ms | <80 ms | 8 |
| ok | <400 ms | <250 ms | 6 |
| poor | >=400 ms | >=250 ms | 3 |

A change must hold for `qualityHold` (750 ms) before it is sent, so a
burst does not flap the encodings. `LinkStats` exposes the estimate, RTT,
jitter, state, chosen quality and pixel format; the session HUD shows the
state.

ARD High Performance has its own receiver-side RCTL loop in
`rfb/ard/media/ratecontrol.go`: loss or one-way queueing above 100 ms
cuts the bitrate, a clean link raises it only when the sender uses at
least 70% of the budget. The viewer does not override the Mac's encoder.

## Mac Companion (MDP)

Over TCP congestion shows as delay and never as loss; over UDP it can show
as either. Two loops limit it, and each works with an
older version on the other side.

Before the first picture the Mac sends 32 datagrams at once (`linkProbe`). The
slowest part of the way spreads them out, so their arrival tells its speed. The
client starts at 70% of that, at most 24 Mbit/s, and the first picture waits up
to 0.6 s for it. Over TCP alone the start is 12 Mbit/s. Later the target passes
90% of the measured speed only as far as pictures really arrive that fast.

`viewer/companionrate.go`, on the client, picks the bitrate:

- The delay of a picture is its arrival minus its capture time, less the
  lowest delay of the last 30 to 60 seconds. The lowest value in a 0.5 s
  window is the standing delay; one large picture does not raise it.
- From 80 ms the target drops below the rate that arrived. The next cut
  waits for pictures captured after the last one. Five cuts without effect
  mean a longer path, and the baseline starts again.
- The target rises only when the Mac uses at least 70% of it, and slower
  after the first cut. A steady delay under 80 ms does not stop it: the
  Mac's encoder adds about 45 ms after a few seconds.
- The client sends `min(target, decode cap)` in `Feedback`, between 500
  and 40,000 kbit/s and at most the user's limit.

`SendGate.swift`, on the Mac, bounds what is in flight:

- A `Ping` follows each picture; the `Pong` acknowledges it. A window
  limits the pictures between capture and `Pong`. It halves when an answer
  is more than 120 ms over the usual round trip, and grows by one with each
  prompt answer.
- While the window is full, the newest captured picture waits unencoded and
  a newer one replaces it. Encoded pictures are never dropped, as the next
  ones refer to them. Sound more than 500 ms late is dropped.
- The bytes in flight are limited as well, to what the bitrate sends in the
  time an answer may take: a detailed picture can be 100 times a small one.

On a narrow link, below 8 Mbit/s, the Mac also:

- limits each keyframe to half a second of the bitrate. Of a desktop it is
  otherwise 0.6 to 1 MB. The limit goes right after it, as it costs moving
  pictures 2 to 12 dB. A smaller picture was measured too: at half the width
  and height text loses 14 dB at 1 Mbit/s, so the size stays.
- sends datagrams at 1.5 times the bitrate instead of 4 times.
- compresses sound with AAC-LC from 5 Mbit/s down (`audioAAC`).
- While more than half of the pictures are skipped, the encoder gets a
  smaller share of the bitrate, down to 10%. It keeps its average, so it
  would otherwise spend the skipped pictures' share on the next one.
- A closed gate lets one picture through after 2 s, and a client that never
  answers is not limited.
- The model is `specs/tla/SendGate.tla`.

`TestSyntheticHost` (`viewer/synthetic_host_test.go`) and
`testServeSyntheticHost` measure both over a slow link. At 4 Mbit/s with
720p60 the median delay after ten seconds was about 0.1 s, against 6 s and
growing before. With real capture of a 1080p60 display full of motion, a
4 Mbit/s link settled at 20 to 28 pictures a second and about 0.1 s. With `MYVNC_TEST_TOKEN` the test measures a real host.

## Decode capacity (High Performance)

The network loop above sees only the link. `viewer/decodelimit.go` adds
the client's decoder as a second limit. The media pipe measures each
second: units received and dropped for a full queue, decode time, and
the queue depth when each unit is taken.

- Decode-limited: units dropped, or mean decode time over 90% of the
  interval between units, or most pictures taken with `unseenBehind`
  others queued. Three such seconds in a row cut a decode cap to 75% of
  the delivered rate (floor 200 kbit/s; a further cut starts from the
  lower of delivered and cap).
- Healthy: no drops, queue at most 1, decode time under 60% of the
  interval. After ten such seconds the cap rises by 10% a second, and is
  cleared once above 60 Mbit/s. Any other second resets both runs; a
  second with no units says nothing.
- The cap goes through `media.Stream.SetDecodeCap` to the rate controller,
  which reports `min(network target, cap)` in the RCTL bandwidth field.
  The Mac's encoder follows that estimate; whether it holds a target
  below the cap is the Mac's choice. The HUD counters carry the state
  (`Stats.MediaDecodeLimited`, `MediaDecodeCapKbps`).
- Frame rate: when decoding is the bottleneck whatever the bitrate (two
  cuts and still limited, or mean decode time over 1/60 s for three
  seconds while over 45 units/s arrive), the pipe calls
  `rfb.Client.LimitMediaFrameRate(true)`, once and for the rest of the
  Session. It sends nothing: `hpOffer` clears `Flag60FPS` (0x1) in the
  offers made from then on (after a display change or
  `RetryHighPerformance`), and logs `limit30`. A mid-session offer is
  unsafe (the Mac names its ports first, and a second offer while the
  capture runs can fail it: remotex didStart error 32000), so none is
  forced. That the Mac then sends 30 fps is UNVERIFIED live. A new
  Session after a reconnect starts at 60 again. `Stats.MediaFrameRate30`
  shows the state.

A hardware decoder that keeps failing falls back too. Predicted pictures
fail in any decoder while a lost one is awaited, so only key pictures
count: the first key picture failing, or three in a row after one
decoded, or 60 predicted pictures failing in a row after a key picture
decoded (about a second), closes it, and the pipe decodes in software
for the rest of its life (also from forced Hardware mode, as a frozen
picture is worse). The decoder's `Info.Fallback` then says "hardware
decode failed, using software". Software that keeps failing is not
replaced; each error asks for a keyframe as before.

On the Standard path the next incremental FramebufferUpdateRequest goes
out when an update's header is read, before it is decoded
(`rfb/reader.go` near line 80), so one update is in flight while the
last decodes; the read loop blocks in the decoder, and TCP pushes back.
With ContinuousUpdates (`rfb/reader.go` near line 196) the server pushes
without asking and only TCP pushes back. Nothing there is changed.

## Profiles

`viewer.Config.ApplyProfile` sets a coherent preset:

| Profile | JPEG | Compression | Max fps | H.264 kbit/s | GOP |
|---|---:|---:|---:|---:|---:|
| LAN | 8 | 2 | unlimited | adaptive | 0 (no forced keyframe) |
| WAN | 6 | 4 | 30 | 15000 | 60 |
| Mobile | 4 | 6 | 30 | 8000 | 120 |

A profile is applied when selected; it is not a mode that tracks later
manual edits. The video page warns when Legacy MJPEG is selected:
MJPEG can use 5-20x the bandwidth of H.264 at similar quality.

## Caches

RFB is server-driven: the client cannot make a server reuse a tile.
MyVNC caches **decoded** Raw, RRE and Hextile tiles keyed by encoding,
size, pixel format and a hash of the wire bytes. A hit skips the decoder
and copies the RGBA tile back; it saves CPU, not wire bytes. Tight and
ZRLE keep zlib state, and H.264/ARD keep decoder state, so they are never
cached. The cache holds at most 8 MiB and only tiles up to 256x256.

CopyRect areas and ARD cursor shapes are counted when reused. The HUD
shows cache hits/misses, CopyRect rectangles and per-encoding traffic
when more than one encoding is in use.

## Mixed encodings

RFB allows a different encoding for every rectangle. A server or relay
can send lossless/delta rectangles for text and UI and H.264/HEVC for
video in the same update; MyVNC decodes each rectangle independently.
`rfb/mixed_test.go` sends Raw, Hextile and CopyRect in one update and
checks the pixels, per-encoding counters and a cache hit. Stock VNC
servers do not implement the hybrid policy, so the encoder side is a
server feature, not something a viewer can impose.

## Keyframes

The ARD media receiver counts access units, key pictures, key-picture
bytes and pictures since the last key. It asks for a keyframe (PLI or a
Refresh for the current size) when the depacketizer reports loss, at most
once per 500 ms. A positive `GOP` additionally asks for one after that
many pictures; 0 lets the Mac choose. The HUD shows keyframes per second
and their share of the traffic; the stats tell whether a fixed GOP is
worth its recovery cost.

RFB H.264 has no standard GOP/LTR control: the server's encoder owns it.
A viewer can only advertise the encoding and report what it measured.

## Screen-content codecs

HEVC Screen Content Coding (palette, intra block copy, transform skip)
and AV1 screen tools save 2-4x over generic HEVC for text and UI.

- `internal/mf` now probes an AV1 Media Foundation decoder and accepts
  AV1 samples as OBUs; `rfb/decode` has a private encoding (51) with the
  same length/flags framing as H.264. It is advertised only when the MFT
  exists, which it does not on a default Windows install.
- `hevcProfile` recognises the Main 4:4:4 SCC profile IDs and reports
  `HEVC SCC`; the installed HEVC MFT decides whether it can decode the
  SCC tools. There is no DXVA profile for SCC, so such a stream falls
  back to software.
- No stock RFB server sends either. This is future-proofing for a native
  PiKVM/NanoKVM-style transport, not a change a stock server can use.

A still picture is encoded again in small steps, each on top of the one before
(`StillRefiner`). A second encoder for still pictures, apart from the moving
ones, was considered and measured against this: with scrolling text the first
pictures after a pause are 7 to 40 ms late, so there is nothing to gain, and
each still would cost 0.6 to 1 MB. Below 8 Mbit/s a step can take the link for
half a second. VideoToolbox does not keep to `DataRateLimits` for these steps.

Over UDP a lost datagram costs a round trip, and every picture behind it waits.
From 0.2% loss on a way of 20 ms and more the Mac adds one parity datagram to
each 10 (from 1% to each 5) datagrams of a picture or of sound (`ParityPlan` in
`MediaPath.swift`). The client's reports tell the loss. Measured with scrolling
text at 100 ms and 2% loss: 4 to 49 pictures a second became 47 to 51, and the
usual delay of a picture fell from about 100 to 15 ms. A local network gets none.
