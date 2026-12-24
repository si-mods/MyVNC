----------------------------- MODULE MediaPath -----------------------------
(* Pictures of an MDP session over TCP or encrypted UDP (MediaPath.swift,
   companion/media.go).

   The host alone chooses the path. A Switch message travels in the TCP stream,
   after the last picture sent there. Each picture has a number and refers to
   the one before, except a keyframe. Over UDP pictures get lost, arrive in any
   order and are sent again until the host forgets them; one that parity repairs
   counts as arrived. The client decodes in
   order, and asks for a keyframe when it cannot go on.

   On a way that became slower the host discards what waits to be sent, and
   sends nothing more over UDP before a keyframe. It may ignore a request for
   one soon after another; the client asks again.

   Epochs number the paths. The code has none: a Switch gives the number of the
   next picture instead, and numbers never repeat. The model passes without
   comparing epochs too.                                                      *)
EXTENDS Naturals, Sequences

CONSTANTS MaxNew,     \* times that the screen changes
          MaxUp,      \* switches to UDP
          MaxFaults   \* pictures forgotten before they arrived, and UDP failures

VARIABLES
  pics,     \* pictures encoded: <<[c |-> content, key |-> keyframe]>>
  screen,   \* content now on the screen
  path,     \* the host's path
  epoch,    \* the host's epoch: odd on UDP
  tcp,      \* TCP stream, oldest first: pictures and switches
  udp,      \* datagram pictures that can still arrive: <<epoch, number>>
  alive,    \* UDP works
  want,     \* a keyframe is asked for
  skip,     \* pictures were discarded: only a keyframe goes over UDP
  cpath, cepoch, \* what the client was told
  got,      \* UDP pictures received and not yet decoded
  last,     \* last picture decoded, 0 for none
  needKey,  \* the client can only go on with a keyframe
  faults

vars == <<pics, screen, path, epoch, tcp, udp, alive, want, skip, cpath, cepoch,
          got, last, needKey, faults>>

Pic(n)   == [kind |-> "pic", n |-> n, epoch |-> epoch]
Mark(e)  == [kind |-> "switch", n |-> 0, epoch |-> e]

Init ==
  /\ pics = <<[c |-> 0, key |-> TRUE]>> /\ screen = 0
  /\ path = "tcp" /\ epoch = 0 /\ tcp = <<Pic(1)>> /\ udp = {} /\ alive \in BOOLEAN
  /\ want = FALSE /\ skip = FALSE /\ cpath = "tcp" /\ cepoch = 0 /\ got = {}
  /\ last = 0 /\ needKey = TRUE /\ faults = 0

(* Encodes and sends on the current path. *)
Send(c, key) ==
  LET n == Len(pics) + 1 IN
  /\ pics' = Append(pics, [c |-> c, key |-> key])
  /\ IF path = "tcp"
       THEN tcp' = Append(tcp, Pic(n)) /\ UNCHANGED udp
       ELSE udp' = (IF skip /\ ~key THEN udp ELSE udp \cup {<<epoch, n>>}) /\ UNCHANGED tcp

Change ==
  /\ screen < MaxNew /\ screen' = screen + 1
  /\ Send(screen + 1, FALSE)
  /\ UNCHANGED <<skip, path, epoch, alive, want, cpath, cepoch, got, last, needKey, faults>>

(* A still screen is encoded again. *)
Keyframe ==
  /\ want /\ want' = FALSE /\ skip' = FALSE
  /\ Send(screen, TRUE)
  /\ UNCHANGED <<screen, path, epoch, alive, cpath, cepoch, got, last, needKey, faults>>

(* A probe came back: UDP works in both directions. *)
Up ==
  /\ path = "tcp" /\ alive /\ epoch < 2 * MaxUp
  /\ path' = "udp" /\ epoch' = epoch + 1 /\ skip' = FALSE
  /\ tcp' = Append(tcp, Mark(epoch + 1))
  /\ UNCHANGED <<pics, screen, udp, alive, want, cpath, cepoch, got, last, needKey, faults>>

(* No answer for a while. It may be a false alarm. The host asks its *)
(* own encoder for a keyframe; pictures encoded before it can still follow.    *)
Down ==
  /\ path = "udp" /\ (~alive \/ faults < MaxFaults)
  /\ faults' = IF alive THEN faults + 1 ELSE faults
  /\ path' = "tcp" /\ epoch' = epoch + 1 /\ skip' = FALSE
  /\ tcp' = Append(tcp, Mark(epoch + 1)) /\ want' \in {want, TRUE}
  /\ UNCHANGED <<pics, screen, udp, alive, cpath, cepoch, got, last, needKey>>

Fail ==
  /\ alive /\ faults < MaxFaults
  /\ faults' = faults + 1 /\ alive' = FALSE
  /\ UNCHANGED <<skip, pics, screen, path, epoch, tcp, udp, want, cpath, cepoch, got, last, needKey>>

Recover ==
  /\ ~alive /\ path = "tcp" /\ epoch < 2 * MaxUp
  /\ alive' = TRUE
  /\ UNCHANGED <<skip, pics, screen, path, epoch, tcp, udp, want, cpath, cepoch, got, last, needKey, faults>>

(* The host forgets a picture that did not arrive. *)
Forget(d) ==
  /\ faults < MaxFaults /\ faults' = faults + 1
  /\ udp' = udp \ {d}
  /\ UNCHANGED <<skip, pics, screen, path, epoch, tcp, alive, want, cpath, cepoch, got, last, needKey>>

(* The way became slower. Everything on it is discarded, a keyframe included. *)
Shed ==
  /\ path = "udp" /\ faults < MaxFaults /\ faults' = faults + 1
  /\ \E d \in udp : d[1] = epoch
  /\ udp' = {d \in udp : d[1] # epoch}
  /\ skip' = TRUE /\ want' \in {want, TRUE}
  /\ UNCHANGED <<pics, screen, path, epoch, tcp, alive, cpath, cepoch, got, last, needKey>>

(* Datagrams can come before the switch, or long after the next. *)
Arrive(d) ==
  /\ alive
  /\ udp' = udp \ {d}
  /\ got' = IF d[1] < cepoch THEN got ELSE got \cup {d}
  /\ UNCHANGED <<skip, pics, screen, path, epoch, tcp, alive, want, cpath, cepoch, last, needKey, faults>>

ReadTCP ==
  /\ tcp # <<>> /\ tcp' = Tail(tcp)
  /\ LET m == Head(tcp) IN
     IF m.kind = "switch"
       THEN /\ cepoch' = m.epoch
            /\ cpath' = IF cpath = "tcp" THEN "udp" ELSE "tcp"
            /\ got' = {d \in got : d[1] >= m.epoch}
            /\ needKey' = (needKey \/ cpath = "udp")
            /\ UNCHANGED last
       ELSE /\ IF needKey /\ ~pics[m.n].key
                 THEN UNCHANGED <<last, needKey>>
                 ELSE last' = m.n /\ needKey' = FALSE
            /\ UNCHANGED <<cpath, cepoch, got>>
  /\ UNCHANGED <<skip, pics, screen, path, epoch, udp, alive, want, faults>>

(* The next picture, or a keyframe that makes those before it needless. *)
Decode(d) ==
  /\ cpath = "udp" /\ d[1] = cepoch
  /\ d[2] > last
  /\ pics[d[2]].key \/ (~needKey /\ d[2] = last + 1)
  /\ last' = d[2] /\ needKey' = FALSE
  /\ got' = {x \in got : x[2] > d[2]}
  /\ UNCHANGED <<skip, pics, screen, path, epoch, tcp, udp, alive, want, cpath, cepoch, faults>>

(* The client has waited for long, and no keyframe is on its way. *)
KeyComing ==
  \/ \E i \in 1..Len(tcp) : tcp[i].kind = "pic" /\ pics[tcp[i].n].key
  \/ \E d \in udp \cup got : d[1] >= cepoch /\ pics[d[2]].key /\ d[2] > last
Stuck ==
  \/ needKey
  \/ cpath = "udp" /\ last < Len(pics) /\ <<cepoch, last + 1>> \notin udp \cup got
Ask ==
  /\ Stuck /\ tcp = <<>> /\ ~want /\ ~KeyComing
  /\ want' = TRUE
  /\ UNCHANGED <<skip, pics, screen, path, epoch, tcp, udp, alive, cpath, cepoch, got, last, needKey, faults>>

Next == Change \/ Shed \/ Keyframe \/ Up \/ Down \/ Fail \/ Recover \/ ReadTCP \/ Ask
        \/ (\E d \in udp : Forget(d) \/ Arrive(d)) \/ (\E d \in got : Decode(d))

Fairness ==
  /\ WF_vars(Keyframe) /\ WF_vars(ReadTCP) /\ WF_vars(Ask)
  /\ WF_vars(Down /\ ~alive)
  /\ WF_vars(\E d \in udp : Arrive(d)) /\ WF_vars(\E d \in got : Decode(d))

Spec == Init /\ [][Next]_vars /\ Fairness

----------------------------------------------------------------------------
TypeOK ==
  /\ path \in {"tcp", "udp"} /\ cpath \in {"tcp", "udp"}
  /\ (path = "udp") = (epoch % 2 = 1) /\ (cpath = "udp") = (cepoch % 2 = 1)
  /\ cepoch <= epoch /\ last <= Len(pics) /\ faults <= MaxFaults
  /\ epoch <= 2 * MaxUp

(* Every decoded picture is a keyframe or follows the one it refers to. *)
Decodable == [][last' # last => \/ pics[last'].key
                                \/ last' = last + 1 /\ ~needKey]_vars

(* The picture never goes back in time. *)
Forward == [][last' >= last]_vars

(* Whatever UDP does, the client ends with what is on the screen. *)
Arrives == <>[](last > 0 /\ pics[last].c = screen)
=============================================================================
