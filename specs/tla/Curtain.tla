------------------------------ MODULE Curtain ------------------------------
(* The privacy curtain of the Mac host and the lock screen (CurtainManager).   *)
(* The curtain covers the Mac's own displays during a session. Esc at the Mac  *)
(* locks it; a sign-in at the Mac takes the curtain away, one by the remote    *)
(* user does not. When a session ends, the Mac locks before the curtain goes.  *)
(* When the host itself ends, its windows go at once, and a second process     *)
(* locks the Mac (CurtainGuard).                                               *)
(* A session makes its virtual display the main one, with the Dock. Who signs  *)
(* in at the Mac gets it back, and the viewer can ask for it again.            *)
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
  bare,      \* the host ended under the curtain and the desktop shows
  away,      \* the main display is the virtual one, which nobody at the Mac sees
  locks      \* bounds how often the Mac locks

vars == <<session, act, curtain, locked, was, recent, waiting, works, asked, signedIn, bare, away, locks>>

TypeOK ==
  /\ session \in BOOLEAN /\ curtain \in BOOLEAN /\ locked \in BOOLEAN
  /\ was \in BOOLEAN /\ recent \in BOOLEAN /\ works \in BOOLEAN /\ asked \in BOOLEAN
  /\ signedIn \in BOOLEAN /\ bare \in BOOLEAN /\ away \in BOOLEAN
  /\ act \in 0..MaxSessions /\ waiting \in 0..MaxSessions /\ locks \in 0..MaxLocks

Init ==
  /\ session = FALSE /\ act = 0 /\ curtain = FALSE
  /\ locked \in BOOLEAN /\ was = FALSE /\ recent = FALSE
  /\ waiting = 0 /\ works = TRUE /\ asked = FALSE /\ signedIn = FALSE /\ bare = FALSE /\ away = FALSE /\ locks = 0

Connect ==
  /\ ~session /\ act < MaxSessions
  /\ session' = TRUE /\ act' = act + 1 /\ curtain' = TRUE /\ away' = TRUE
  /\ was' = locked /\ signedIn' = FALSE
  /\ UNCHANGED <<asked, locked, recent, waiting, works, bare, locks>>

(* The session ends with "Lock Mac on disconnect". The lock can fail. *)
Disconnect ==
  /\ session
  /\ session' = FALSE /\ waiting' = act /\ away' = FALSE
  /\ works' \in BOOLEAN /\ asked' = (works' \/ bare) \* the guard still tries
  /\ UNCHANGED <<act, curtain, locked, was, recent, signedIn, bare, locks>>

(* The Mac locks: Esc at the Mac, the request at the end, or its idle timer. *)
Lock ==
  /\ ~locked
  /\ \/ asked /\ asked' = FALSE /\ UNCHANGED locks
     \/ locks < MaxLocks /\ locks' = locks + 1 /\ UNCHANGED asked
  /\ locked' = TRUE /\ bare' = FALSE
  /\ UNCHANGED <<away, session, act, curtain, was, recent, waiting, works, signedIn>>

RemoteKey ==
  /\ session /\ recent' = TRUE
  /\ UNCHANGED <<away, asked, session, act, curtain, locked, was, waiting, works, signedIn, bare, locks>>

(* The key that ends the password is a remote key. *)
RemoteSignIn ==
  /\ session /\ locked
  /\ locked' = FALSE /\ recent' = TRUE
  /\ UNCHANGED <<away, asked, session, act, curtain, was, waiting, works, signedIn, bare, locks>>

LocalSignIn ==
  /\ locked
  /\ locked' = FALSE /\ signedIn' = TRUE
  /\ UNCHANGED <<away, asked, session, act, curtain, was, recent, waiting, works, bare, locks>>

(* remoteSignIn is far longer than the time between two checks. *)
Forget ==
  /\ recent /\ was = locked
  /\ recent' = FALSE
  /\ UNCHANGED <<away, asked, session, act, curtain, locked, was, waiting, works, signedIn, bare, locks>>

(* checkLock *)
Check ==
  /\ curtain /\ was # locked
  /\ was' = locked
  /\ curtain' = (locked \/ recent)
  /\ away' = (away /\ curtain') \* CurtainManager.onOpened
  /\ UNCHANGED <<asked, session, act, locked, recent, waiting, works, signedIn, bare, locks>>

(* The viewer gathers the windows: it wants the desktop back. *)
Gather ==
  /\ session /\ ~away /\ away' = TRUE
  /\ UNCHANGED <<asked, session, act, curtain, locked, was, recent, waiting, works, signedIn, bare, locks>>

(* waitForLock: also ends after three seconds. By then the Mac has locked, and *)
(* somebody may have signed in again, or it does not lock at all. *)
Finish ==
  /\ waiting # 0
  /\ waiting # act \/ locked \/ ~asked
  /\ waiting' = 0
  /\ curtain' = IF waiting = act THEN FALSE ELSE curtain
  /\ UNCHANGED <<away, asked, session, act, locked, was, recent, works, signedIn, bare, locks>>

(* The host crashes or is killed. The guard does nothing on a locked Mac. *)
Crash ==
  /\ curtain
  /\ session' = FALSE /\ curtain' = FALSE /\ waiting' = 0 /\ away' = FALSE
  /\ bare' = ~locked /\ asked' = ~locked
  /\ works' = TRUE
  /\ UNCHANGED <<act, locked, was, recent, signedIn, locks>>

Next == Connect \/ Disconnect \/ Crash \/ Lock \/ RemoteKey \/ RemoteSignIn
          \/ LocalSignIn \/ Forget \/ Check \/ Gather \/ Finish

Spec == Init /\ [][Next]_vars /\ WF_vars(Check) /\ WF_vars(Finish)
             /\ WF_vars(Lock /\ asked)

----------------------------------------------------------------------------
(* During a session the displays are open only to somebody who signed in there. *)
Private == session /\ ~curtain => signedIn

(* The curtain opens on the desktop only for that person, or when the Mac *)
(* cannot lock, or with the host's end, which nothing can prevent. *)
NoFlash == [][curtain /\ ~curtain' => locked \/ signedIn \/ ~works \/ bare']_vars

(* After such an end the Mac locks. *)
Guarded == bare ~> ~bare /\ locked

(* Whoever the curtain opens for finds the Dock on a display they see. *)
Usable == [][curtain /\ ~curtain' => ~away']_vars

(* No black screen without a session. *)
Opens == ~session ~> (~curtain \/ session)
=============================================================================
