------------------------------ MODULE SendGate ------------------------------
(* The Mac host's send gate (SendGate.swift, ScreenCaptureEncoder.swift).

   Captured pictures are encoded and sent in order over one reliable stream.
   A Ping follows each picture and the client's Pong acknowledges it. A window
   limits the pictures between capture and acknowledgement: it shrinks when an
   answer is overdue and grows with each prompt one. The bytes in flight are
   limited too: pictures sent may close the gate until one is received. While the gate is closed a
   captured picture is held instead of encoded, and a newer one replaces it. A
   poll encodes the held picture once the gate opens. A client that never
   answers must not stop the picture, so a closed gate admits one picture after
   a time limit.

   The encoder may drop a picture to keep its bitrate, which frees its place.
   The newest one is then held again, as no other shows the screen. When a link
   became slower, all pictures on their way are discarded and the newest one
   starts over as a keyframe.

   Pictures are numbered by capture. Encoded pictures refer to the previous
   encoded one, so none may be lost after encoding unless a keyframe follows. *)
EXTENDS Naturals, Sequences

CONSTANTS MaxPic,    \* pictures captured in a behavior
          MaxWindow, \* largest window
          MaxDrops,  \* pictures dropped by the encoder, and times all are discarded
          Answers    \* TRUE: the client answers pings; FALSE: it never does

VARIABLES captured,  \* number of the last captured picture
          held,      \* held picture, 0 for none
          enc,       \* pictures in the encoder, oldest first
          wire,      \* pictures sent and not yet received, oldest first
          unacked,   \* pictures sent and not yet acknowledged
          window,    \* pictures that may be in flight
          shown,     \* last picture the client received
          expired,   \* the time limit of the closed gate passed
          heavy,     \* the bytes in flight reach their limit
          drops,     \* drops so far
          extra      \* pictures admitted by the time limit and not acknowledged

vars == <<captured, held, enc, wire, unacked, window, shown, expired, heavy, drops, extra>>

InFlight == Len(enc) + unacked
Below    == InFlight < window /\ ~heavy
Open     == Below \/ expired

Init == /\ captured = 0 /\ held = 0 /\ enc = <<>> /\ wire = <<>>
        /\ unacked = 0 /\ window = MaxWindow /\ shown = 0
        /\ expired = FALSE /\ heavy = FALSE /\ drops = 0 /\ extra = 0

Admit(n) == /\ enc' = Append(enc, n)
            /\ held' = 0
            /\ expired' = FALSE
            /\ extra' = IF Below THEN extra ELSE extra + 1

Capture == /\ captured < MaxPic
           /\ captured' = captured + 1
           /\ IF Open
                THEN Admit(captured + 1)
                ELSE held' = captured + 1 /\ UNCHANGED <<enc, expired, extra>>
           /\ UNCHANGED <<drops, wire, unacked, window, shown, heavy>>

Poll == /\ held # 0 /\ Open
        /\ Admit(held)
        /\ UNCHANGED <<drops, captured, wire, unacked, window, shown, heavy>>

Encoded == /\ enc # <<>>
           /\ wire' = Append(wire, Head(enc))
           /\ enc' = Tail(enc)
           /\ unacked' = unacked + 1
           /\ heavy' \in {heavy, TRUE}
           /\ UNCHANGED <<drops, captured, held, window, shown, expired, extra>>

Drop == /\ enc # <<>> /\ drops < MaxDrops /\ drops' = drops + 1
        /\ enc' = Tail(enc)
        /\ held' = IF Head(enc) = captured THEN captured ELSE held
        /\ extra' = IF extra > 0 THEN extra - 1 ELSE 0
        /\ UNCHANGED <<captured, wire, unacked, window, shown, expired, heavy>>

\* Late answers of discarded pictures count for nothing.
Shed == /\ Answers /\ wire # <<>> /\ drops < MaxDrops /\ drops' = drops + 1
        /\ wire' = <<>> /\ enc' = <<>> /\ held' = captured
        /\ unacked' = 0 /\ heavy' = FALSE /\ extra' = 0
        /\ UNCHANGED <<captured, window, shown, expired>>

Receive == /\ wire # <<>>
           /\ shown' = Head(wire)
           /\ wire' = Tail(wire)
           /\ IF Answers
                THEN /\ unacked' = unacked - 1
                     /\ heavy' \in {FALSE, heavy /\ unacked > 1}
                     /\ extra' = IF extra > 0 THEN extra - 1 ELSE 0
                     /\ window' \in {window, IF window < MaxWindow THEN window + 1 ELSE window}
                ELSE UNCHANGED <<unacked, extra, window, heavy>>
           /\ UNCHANGED <<drops, captured, held, enc, expired>>

\* An answer is overdue. What is in flight above the new window drains first.
Shrink == /\ unacked > 0 /\ window > 1
          /\ window' = IF InFlight \div 2 > 1
                         THEN IF InFlight \div 2 < window THEN InFlight \div 2 ELSE window
                         ELSE 1
          /\ UNCHANGED <<drops, captured, held, enc, wire, unacked, shown, expired, heavy, extra>>

Expire == /\ ~Open /\ enc = <<>>
          /\ expired' = TRUE
          /\ UNCHANGED <<drops, captured, held, enc, wire, unacked, window, shown, heavy, extra>>

Next == Capture \/ Poll \/ Encoded \/ Drop \/ Shed \/ Receive \/ Shrink \/ Expire

\* Capture is not fair: the screen may stop changing at any time.
Spec == Init /\ [][Next]_vars /\ WF_vars(Poll) /\ WF_vars(Encoded)
             /\ WF_vars(Receive) /\ WF_vars(Expire)

TypeOK == /\ captured \in 0..MaxPic /\ held \in 0..MaxPic
          /\ enc \in Seq(1..MaxPic) /\ wire \in Seq(1..MaxPic)
          /\ unacked \in 0..MaxPic /\ window \in 1..MaxWindow
          /\ shown \in 0..MaxPic /\ expired \in BOOLEAN
          /\ heavy \in BOOLEAN /\ drops \in 0..MaxDrops /\ extra \in 0..MaxPic

\* Only the time limit puts more in flight than the largest window.
Bounded == InFlight <= MaxWindow + extra

Path == wire \o enc
LastSent == IF Path = <<>> THEN shown ELSE Path[Len(Path)]

\* The newest picture is held or already admitted: never lost.
NewestKept == captured = IF held # 0 THEN held ELSE LastSent

\* Pictures are received in capture order.
InOrder == \A i \in 1..Len(Path) :
             Path[i] > (IF i = 1 THEN shown ELSE Path[i - 1])

\* Once the screen stops changing, the client shows its last picture.
Settles == \A n \in 1..MaxPic : (captured = n) ~> (shown = n \/ captured > n)
=============================================================================
