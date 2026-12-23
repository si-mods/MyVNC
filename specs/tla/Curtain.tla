------------------------------ MODULE Curtain ------------------------------
(* The privacy curtain of the Mac host and the lock screen (CurtainManager).   *)
(* The curtain covers the Mac's own displays during a session. Esc at the Mac  *)
(* locks it; a sign-in at the Mac takes the curtain away, one by the remote    *)
(* user does not. When a session ends, the Mac locks before the curtain goes.  *)
EXTENDS Naturals

CONSTANTS MaxSessions, MaxLocks

VARIABLES
  session,   \* a client is connected
  act,       \* CurtainManager.activation: sessions so far
  curtain,   \* the curtain is up
  locked,    \* the lock screen shows
  was,       \* CurtainManager.wasLocked: what the last check saw
  recent,    \* a remote key within the last remoteSignIn seconds
  waiting,   \* activation whose end waits for the lock, 0 for none
  works,     \* the Mac locks when asked to
  asked,     \* the request to lock at the end is still to take effect
  signedIn,  \* somebody signed in at the Mac since the session began
  locks      \* bounds how often the Mac locks

vars == <<session, act, curtain, locked, was, recent, waiting, works, asked, signedIn, locks>>

TypeOK ==
  /\ session \in BOOLEAN /\ curtain \in BOOLEAN /\ locked \in BOOLEAN
  /\ was \in BOOLEAN /\ recent \in BOOLEAN /\ works \in BOOLEAN /\ asked \in BOOLEAN /\ signedIn \in BOOLEAN
  /\ act \in 0..MaxSessions /\ waiting \in 0..MaxSessions /\ locks \in 0..MaxLocks

Init ==
  /\ session = FALSE /\ act = 0 /\ curtain = FALSE
  /\ locked \in BOOLEAN /\ was = FALSE /\ recent = FALSE
  /\ waiting = 0 /\ works = TRUE /\ asked = FALSE /\ signedIn = FALSE /\ locks = 0

Connect ==
  /\ ~session /\ act < MaxSessions
  /\ session' = TRUE /\ act' = act + 1 /\ curtain' = TRUE
  /\ was' = locked /\ signedIn' = FALSE
  /\ UNCHANGED <<asked, locked, recent, waiting, works, locks>>

(* The session ends with "Lock Mac on disconnect". The lock can fail. *)
Disconnect ==
  /\ session
  /\ session' = FALSE /\ waiting' = act
  /\ works' \in BOOLEAN /\ asked' = works'
  /\ UNCHANGED <<act, curtain, locked, was, recent, signedIn, locks>>

(* The Mac locks: Esc at the Mac, the request at the end, or its idle timer. *)
Lock ==
  /\ ~locked
  /\ \/ asked /\ asked' = FALSE /\ UNCHANGED locks
     \/ locks < MaxLocks /\ locks' = locks + 1 /\ UNCHANGED asked
  /\ locked' = TRUE
  /\ UNCHANGED <<session, act, curtain, was, recent, waiting, works, signedIn>>

RemoteKey ==
  /\ session /\ recent' = TRUE
  /\ UNCHANGED <<asked, session, act, curtain, locked, was, waiting, works, signedIn, locks>>

(* The key that ends the password is a remote key. *)
RemoteSignIn ==
  /\ session /\ locked
  /\ locked' = FALSE /\ recent' = TRUE
  /\ UNCHANGED <<asked, session, act, curtain, was, waiting, works, signedIn, locks>>

LocalSignIn ==
  /\ locked
  /\ locked' = FALSE /\ signedIn' = TRUE
  /\ UNCHANGED <<asked, session, act, curtain, was, recent, waiting, works, locks>>

(* remoteSignIn is far longer than the time between two checks. *)
Forget ==
  /\ recent /\ was = locked
  /\ recent' = FALSE
  /\ UNCHANGED <<asked, session, act, curtain, locked, was, waiting, works, signedIn, locks>>

(* checkLock *)
Check ==
  /\ curtain /\ was # locked
  /\ was' = locked
  /\ curtain' = (locked \/ recent)
  /\ UNCHANGED <<asked, session, act, locked, recent, waiting, works, signedIn, locks>>

(* waitForLock: also ends after three seconds. By then the Mac has locked, and *)
(* somebody may have signed in again, or it does not lock at all. *)
Finish ==
  /\ waiting # 0
  /\ waiting # act \/ locked \/ ~asked
  /\ waiting' = 0
  /\ curtain' = IF waiting = act THEN FALSE ELSE curtain
  /\ UNCHANGED <<asked, session, act, locked, was, recent, works, signedIn, locks>>

Next == Connect \/ Disconnect \/ Lock \/ RemoteKey \/ RemoteSignIn
          \/ LocalSignIn \/ Forget \/ Check \/ Finish

Spec == Init /\ [][Next]_vars /\ WF_vars(Check) /\ WF_vars(Finish)
             /\ WF_vars(Lock /\ asked)

----------------------------------------------------------------------------
(* During a session the displays are open only to somebody who signed in there. *)
Private == session /\ ~curtain => signedIn

(* The curtain opens on the desktop only for that person, or when the Mac *)
(* cannot lock. *)
NoFlash == [][curtain /\ ~curtain' => locked \/ signedIn \/ ~works]_vars

(* No black screen without a session. *)
Opens == ~session ~> (~curtain \/ session)
=============================================================================
