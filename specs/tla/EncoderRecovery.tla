-------------------------- MODULE EncoderRecovery --------------------------
(* The Mac host's encoder recovery (EncoderRecovery.swift,
   ScreenCaptureEncoder.swift).

   The host gives pictures to an encoder session and gets them back in order.
   A session may stop answering at any time. After a time limit the host starts
   a new one, which begins with a keyframe: the hardware once more, and the
   software when the hardware fails again soon. From the software it goes back
   to try the hardware. An old session may still answer after its end. Such a
   picture refers to pictures that the client does not get, so it must not be
   sent.                                                                     *)
EXTENDS Naturals, Sequences, FiniteSets

CONSTANTS MaxPic,    \* pictures captured in a behavior
          MaxEpoch,  \* no probe of the hardware from this session on
          MaxFaults  \* times that the hardware changes state or a session stalls

VARIABLES mode,     \* "hw" or "sw": the encoder in use
          epoch,    \* number of the session in use
          stalled,  \* the session in use stopped answering
          recent,   \* the session is a restart that has not proved itself
          broken,   \* the hardware is out of order
          next,     \* number of the next picture
          refs,     \* pictures since the session's keyframe
          queue,    \* answers to come: [e: epoch, n: picture, r: place after the keyframe]
          sent,     \* what the client got last: [e, n, r]
          latest,   \* picture that must reach the client
          faults    \* faults so far

vars == <<mode, epoch, stalled, recent, broken, next, refs, queue, sent, latest, faults>>

Init == /\ mode = "hw" /\ epoch = 1 /\ stalled = FALSE /\ recent = FALSE
        /\ broken \in BOOLEAN /\ next = 1 /\ refs = 0 /\ queue = <<>>
        /\ sent = [e |-> 0, n |-> 0, r |-> 0] /\ latest = 0 /\ faults = 0

Submit(e, n, r) == Append(queue, [e |-> e, n |-> n, r |-> r])

\* At most two pictures are in the encoder; the newest waits outside.
InEncoder == Cardinality({i \in 1..Len(queue) : queue[i].e = epoch})

Capture == /\ next <= MaxPic /\ InEncoder < 2
           /\ queue' = Submit(epoch, next, refs)
           /\ latest' = next /\ next' = next + 1 /\ refs' = refs + 1
           /\ UNCHANGED <<mode, epoch, stalled, recent, broken, sent, faults>>

\* The environment: the hardware breaks, is repaired, or a session goes silent.
Break  == /\ faults < MaxFaults /\ faults' = faults + 1 /\ broken' = ~broken
          /\ UNCHANGED <<mode, epoch, stalled, recent, next, refs, queue, sent, latest>>
Stall  == /\ faults < MaxFaults /\ faults' = faults + 1
          /\ ~stalled /\ mode = "hw" /\ stalled' = TRUE
          /\ UNCHANGED <<mode, epoch, recent, broken, next, refs, queue, sent, latest>>

Silent == stalled \/ (mode = "hw" /\ broken)

Answer == /\ queue # <<>>
          /\ LET a == Head(queue) IN
             /\ a.e = epoch => ~Silent
             /\ sent' = IF a.e = epoch THEN a ELSE sent
             /\ recent' = IF a.e = epoch THEN FALSE ELSE recent
          /\ queue' = Tail(queue)
          /\ UNCHANGED <<mode, epoch, stalled, broken, next, refs, latest, faults>>

\* An old session never answers.
Lose == /\ queue # <<>> /\ Head(queue).e # epoch
        /\ queue' = Tail(queue)
        /\ UNCHANGED <<mode, epoch, stalled, recent, broken, next, refs, sent, latest, faults>>

\* The new session encodes the last picture again, as its keyframe.
Restart(m) == /\ mode' = m /\ epoch' = epoch + 1 /\ stalled' = FALSE
              /\ recent' = TRUE /\ refs' = 1
              /\ queue' = Append(queue, [e |-> epoch + 1, n |-> latest, r |-> 0])
              /\ UNCHANGED <<broken, next, sent, latest, faults>>

Waiting == \E i \in 1..Len(queue) : queue[i].e = epoch

Recover == /\ Waiting /\ Silent
           /\ Restart(IF recent THEN "sw" ELSE "hw")

Probe == /\ mode = "sw" /\ latest # 0 /\ epoch < MaxEpoch
         /\ Restart("hw")

Next == Capture \/ Break \/ Stall \/ Answer \/ Lose \/ Recover \/ Probe

Spec == Init /\ [][Next]_vars /\ WF_vars(Answer) /\ WF_vars(Lose)
             /\ WF_vars(Recover) /\ WF_vars(Capture)

TypeOK == /\ mode \in {"hw", "sw"} /\ epoch \in 1..(MaxEpoch + 2 * MaxFaults + 2)
          /\ next \in 1..(MaxPic + 1) /\ latest \in 0..MaxPic

\* Every picture the client gets is a keyframe or follows the one it had.
Decodable == [][sent' # sent =>
                  sent'.r = 0 \/ (sent'.e = sent.e /\ sent'.r = sent.r + 1)]_vars
\* The picture never goes back in time.
Forward == [][sent'.n >= sent.n]_vars
\* Whatever breaks, the last picture arrives.
Arrives == <>[](sent.n = latest /\ latest = MaxPic)
=============================================================================
