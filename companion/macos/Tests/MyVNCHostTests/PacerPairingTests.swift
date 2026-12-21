import Foundation
import MyVNCHostCore
import XCTest

final class PacerPairingTests: XCTestCase {
    private final class TestClock: @unchecked Sendable {
        private let lock = NSLock()
        private var current: Date

        init(_ initial: Date) {
            self.current = initial
        }

        func now() -> Date {
            lock.lock()
            defer { lock.unlock() }
            return current
        }

        func advance(by seconds: TimeInterval) {
            lock.lock()
            current = current.addingTimeInterval(seconds)
            lock.unlock()
        }
    }

    // MARK: - AdaptiveFramePacer Tests

    func testPacerActiveToIdleToDeepIdleAndInputWakeup() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        var pacer = AdaptiveFramePacer(maxFPS: 120, now: t0)

        XCTAssertEqual(pacer.currentTargetFPS, 120)
        XCTAssertEqual(pacer.currentTier, .active)
        XCTAssertFalse(pacer.settledKeyframePending)
        XCTAssertTrue(pacer.crispFrameSentForCurrentSettle)

        // Still active at 2.9s
        let stillActive = pacer.tick(at: t0.addingTimeInterval(2.9))
        XCTAssertNil(stillActive.targetFPS)
        XCTAssertFalse(stillActive.requestCrispKeyframe)
        XCTAssertEqual(stillActive.bitrateMultiplier, 1.0)
        XCTAssertEqual(pacer.currentTargetFPS, 120)
        XCTAssertEqual(pacer.currentTier, .active)

        // Transitions to idle (30 fps) at 3.0s
        let toIdle = pacer.tick(at: t0.addingTimeInterval(3.0))
        XCTAssertEqual(toIdle.targetFPS, 30)
        XCTAssertFalse(toIdle.requestCrispKeyframe)
        XCTAssertEqual(toIdle.bitrateMultiplier, 1.0)
        XCTAssertEqual(pacer.currentTargetFPS, 30)
        XCTAssertEqual(pacer.currentTier, .idle)

        // Subsequent ticks while idle do not re-emit targetFPS
        let steadyIdle = pacer.tick(at: t0.addingTimeInterval(10.0))
        XCTAssertNil(steadyIdle.targetFPS)
        XCTAssertEqual(pacer.currentTargetFPS, 30)

        // Transitions to deep idle (15 fps) at 15.0s
        let toDeepIdle = pacer.tick(at: t0.addingTimeInterval(15.0))
        XCTAssertEqual(toDeepIdle.targetFPS, 15)
        XCTAssertFalse(toDeepIdle.requestCrispKeyframe)
        XCTAssertEqual(toDeepIdle.bitrateMultiplier, 1.0)
        XCTAssertEqual(pacer.currentTargetFPS, 15)
        XCTAssertEqual(pacer.currentTier, .deepIdle)

        // User input immediately wakes back to maxFPS (120)
        let wakeTime = t0.addingTimeInterval(20.0)
        let wakeAction = pacer.recordUserInput(at: wakeTime)
        XCTAssertEqual(wakeAction.targetFPS, 120)
        XCTAssertFalse(wakeAction.requestCrispKeyframe)
        XCTAssertEqual(wakeAction.bitrateMultiplier, 1.0)
        XCTAssertEqual(pacer.currentTargetFPS, 120)
        XCTAssertEqual(pacer.currentTier, .active)
        XCTAssertEqual(pacer.lastInputTime, wakeTime)
        XCTAssertFalse(pacer.settledKeyframePending)
        XCTAssertFalse(pacer.crispFrameSentForCurrentSettle)

        // Second immediate input does not re-emit targetFPS
        let secondInput = pacer.recordUserInput(at: wakeTime.addingTimeInterval(0.05))
        XCTAssertNil(secondInput.targetFPS)
        XCTAssertFalse(secondInput.requestCrispKeyframe)
    }

    func testPacerCrispSettledKeyframeFiresExactlyOnceAndCancelsOnNewInput() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        var pacer = AdaptiveFramePacer(maxFPS: 120, settleDelaySeconds: 0.35, crispBitrateBoostFactor: 1.5, now: t0)

        // User scrolls and content changes
        _ = pacer.recordUserInput(at: t0.addingTimeInterval(1.0))
        _ = pacer.recordFrameActivity(changed: true, at: t0.addingTimeInterval(1.05))
        XCTAssertEqual(pacer.lastInputTime, t0.addingTimeInterval(1.0))
        XCTAssertEqual(pacer.lastContentChangeTime, t0.addingTimeInterval(1.05))
        XCTAssertFalse(pacer.crispFrameSentForCurrentSettle)

        // At +0.20s after last change: settle is pending, keyframe not yet requested
        let preSettle = pacer.tick(at: t0.addingTimeInterval(1.25))
        XCTAssertFalse(preSettle.requestCrispKeyframe)
        XCTAssertEqual(preSettle.bitrateMultiplier, 1.0)
        XCTAssertTrue(pacer.settledKeyframePending)
        XCTAssertFalse(pacer.crispFrameSentForCurrentSettle)

        // New user input at +0.25s cancels the pending settle
        let cancelAction = pacer.recordUserInput(at: t0.addingTimeInterval(1.30))
        XCTAssertFalse(cancelAction.requestCrispKeyframe)
        XCTAssertFalse(pacer.settledKeyframePending)
        XCTAssertFalse(pacer.crispFrameSentForCurrentSettle)

        // At 1.45s (0.40s after original frame change, but only 0.15s after new input): must NOT fire yet
        let stillWaiting = pacer.tick(at: t0.addingTimeInterval(1.45))
        XCTAssertFalse(stillWaiting.requestCrispKeyframe)
        XCTAssertEqual(stillWaiting.bitrateMultiplier, 1.0)
        XCTAssertTrue(pacer.settledKeyframePending)

        // At 1.64s (0.34s after input at 1.30s): still before 0.35s threshold
        let almostSettled = pacer.tick(at: t0.addingTimeInterval(1.64))
        XCTAssertFalse(almostSettled.requestCrispKeyframe)
        XCTAssertTrue(pacer.settledKeyframePending)

        // At 1.65s (exactly 0.35s after input at 1.30s): fires crisp keyframe with 1.5x boost
        let settled = pacer.tick(at: t0.addingTimeInterval(1.65))
        XCTAssertTrue(settled.requestCrispKeyframe)
        XCTAssertEqual(settled.bitrateMultiplier, 1.5)
        XCTAssertNil(settled.targetFPS)
        XCTAssertFalse(pacer.settledKeyframePending)
        XCTAssertTrue(pacer.crispFrameSentForCurrentSettle)

        // Subsequent ticks and unchanged frames must NEVER spam crisp keyframes
        for offset in [1.66, 2.0, 4.3, 10.0, 20.0] {
            let later = pacer.tick(at: t0.addingTimeInterval(offset))
            XCTAssertFalse(later.requestCrispKeyframe, "Unexpected crisp keyframe at offset \(offset)")
            XCTAssertEqual(later.bitrateMultiplier, 1.0)
        }
        let unchangedFrame = pacer.recordFrameActivity(changed: false, at: t0.addingTimeInterval(21.0))
        XCTAssertFalse(unchangedFrame.requestCrispKeyframe)
        XCTAssertEqual(unchangedFrame.bitrateMultiplier, 1.0)

        // New content change from deep idle wakes back to maxFPS and allows one new crisp settle
        let contentWake = pacer.recordFrameActivity(changed: true, at: t0.addingTimeInterval(25.0))
        XCTAssertEqual(contentWake.targetFPS, 120)
        XCTAssertFalse(contentWake.requestCrispKeyframe)
        XCTAssertFalse(pacer.crispFrameSentForCurrentSettle)

        let secondSettle = pacer.recordFrameActivity(changed: false, at: t0.addingTimeInterval(25.35))
        XCTAssertTrue(secondSettle.requestCrispKeyframe)
        XCTAssertEqual(secondSettle.bitrateMultiplier, 1.5)
        XCTAssertTrue(pacer.crispFrameSentForCurrentSettle)

        let afterSecondSettle = pacer.tick(at: t0.addingTimeInterval(25.70))
        XCTAssertFalse(afterSecondSettle.requestCrispKeyframe)
    }

    func testPacerConfigClampingAndBitrateBoostClamping() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)

        // Out-of-range FPS and boost values are safely clamped
        let lowPacer = AdaptiveFramePacer(
            maxFPS: 10,
            idleFPS: 60,
            deepIdleFPS: 45,
            crispBitrateBoostFactor: 0.5,
            maxBitrateKbps: 25_000,
            now: t0
        )
        XCTAssertEqual(lowPacer.config.maxFPS, 30)
        XCTAssertEqual(lowPacer.config.idleFPS, 30)
        XCTAssertEqual(lowPacer.config.deepIdleFPS, 30)
        XCTAssertEqual(lowPacer.config.crispBitrateBoostFactor, 1.0)
        XCTAssertEqual(lowPacer.config.maxBitrateKbps, 25_000)

        var highPacer = AdaptiveFramePacer(
            maxFPS: 240,
            idleFPS: 30,
            deepIdleFPS: 15,
            crispBitrateBoostFactor: 1.5,
            maxBitrateKbps: 40_000,
            now: t0
        )
        XCTAssertEqual(highPacer.config.maxFPS, 120)

        _ = highPacer.recordFrameActivity(changed: true, at: t0)
        let crisp = highPacer.tick(at: t0.addingTimeInterval(0.4))
        XCTAssertTrue(crisp.requestCrispKeyframe)
        XCTAssertEqual(crisp.bitrateMultiplier, 1.5)

        // Unclamped boost within ceiling: 12_000 * 1.5 = 18_000
        XCTAssertEqual(highPacer.effectiveBitrateKbps(baseBitrateKbps: 12_000, for: crisp), 18_000)
        // Clamped to maxBitrateKbps: 30_000 * 1.5 = 45_000 -> 40_000
        XCTAssertEqual(highPacer.effectiveBitrateKbps(baseBitrateKbps: 30_000, for: crisp), 40_000)
        // Custom caller cap also respected
        XCTAssertEqual(crisp.boostedBitrateKbps(baseBitrateKbps: 20_000, maxBitrateKbps: 24_000), 24_000)

        // Non-crisp action keeps base bitrate (still clamped to maxBitrateKbps)
        let steady = highPacer.tick(at: t0.addingTimeInterval(0.5))
        XCTAssertFalse(steady.requestCrispKeyframe)
        XCTAssertEqual(highPacer.effectiveBitrateKbps(baseBitrateKbps: 12_000, for: steady), 12_000)

        // Dynamic maxFPS update clamps currentTargetFPS immediately
        let lowered = highPacer.updateMaxFPS(60, at: t0.addingTimeInterval(0.6))
        XCTAssertEqual(lowered.targetFPS, 60)
        XCTAssertEqual(highPacer.currentTargetFPS, 60)

        // Direct jump from active into idle while settle is pending emits both FPS change and crisp keyframe once
        var jumpPacer = AdaptiveFramePacer(maxFPS: 120, now: t0)
        _ = jumpPacer.recordUserInput(at: t0)
        let jumped = jumpPacer.tick(at: t0.addingTimeInterval(4.0))
        XCTAssertEqual(jumped.targetFPS, 30)
        XCTAssertTrue(jumped.requestCrispKeyframe)
        XCTAssertEqual(jumped.bitrateMultiplier, 1.5)
        XCTAssertTrue(jumpPacer.crispFrameSentForCurrentSettle)

        // Out-of-order timestamps never crash or regress state
        let stale = jumpPacer.tick(at: t0.addingTimeInterval(-5.0))
        XCTAssertFalse(stale.requestCrispKeyframe)

        // Reset restores active maxFPS and clean settled state
        jumpPacer.reset(at: t0.addingTimeInterval(10.0))
        XCTAssertEqual(jumpPacer.currentTargetFPS, 120)
        XCTAssertFalse(jumpPacer.settledKeyframePending)
        XCTAssertTrue(jumpPacer.crispFrameSentForCurrentSettle)
    }

    // MARK: - PairingManager Tests

    func testOneTimeCodeFormatAndTwoMinuteExpiry() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        let manager = PairingManager(persistentToken: "")

        // Verify generated codes are always 6 ASCII digits across multiple generations
        var seenCodes = Set<String>()
        for _ in 0..<25 {
            let generated = manager.generateOneTimeCode(at: t0)
            XCTAssertEqual(generated.code.count, 6)
            XCTAssertTrue(generated.code.allSatisfy { $0 >= "0" && $0 <= "9" }, "Expected 6 digits, got \(generated.code)")
            XCTAssertEqual(generated.createdAt, t0)
            XCTAssertEqual(generated.expiresAt, t0.addingTimeInterval(120.0))
            seenCodes.insert(generated.code)
        }
        XCTAssertGreaterThan(seenCodes.count, 1)

        // Check expiry boundaries (valid at 119.5s, expired at 120.0s)
        let code = manager.generateOneTimeCode(at: t0)
        let beforeExpiryStatus = manager.status(at: t0.addingTimeInterval(119.5))
        XCTAssertEqual(beforeExpiryStatus.activeCode, code.code)
        XCTAssertEqual(beforeExpiryStatus.activeCodeRemainingSeconds, 1)

        let atExpiryStatus = manager.status(at: t0.addingTimeInterval(120.0))
        XCTAssertNil(atExpiryStatus.activeCode)
        XCTAssertEqual(atExpiryStatus.activeCodeRemainingSeconds, 0)

        // Verification after 120s must fail
        let expiredResult = manager.verify(proofVerifier: { $0 == code.code }, at: t0.addingTimeInterval(120.0))
        XCTAssertEqual(expiredResult, .invalid)
    }

    func testOneTimeCodeSingleUseConsumptionAndHMACProof() throws {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        let manager = PairingManager(persistentToken: "PERSISTENT-SECRET") {
            t0
        } codeGenerator: {
            "482916"
        }

        let otc = manager.generateOneTimeCode(at: t0)
        XCTAssertEqual(otc.code, "482916")
        manager.setEnteredDigitsCount(4)
        XCTAssertEqual(manager.status(at: t0).enteredDigitsCount, 4)

        // Simulate real MYC1 HMAC proof computed with the 6-digit code
        let serverNonce = Data(0..<32)
        let clientNonce = Data(32..<64)
        let clientProof = try computeClientProof(token: "482916", serverNonce: serverNonce, clientNonce: clientNonce)

        let (firstResult, matchedSecret) = manager.verifyWithMatchedSecret(
            proofVerifier: { candidate in
                guard let expected = try? computeClientProof(
                    token: candidate,
                    serverNonce: serverNonce,
                    clientNonce: clientNonce
                ) else {
                    return false
                }
                return constantTimeEqual(expected, clientProof)
            },
            at: t0.addingTimeInterval(30.0)
        )
        XCTAssertEqual(firstResult, .accepted(usedOneTimeCode: true))
        XCTAssertEqual(matchedSecret, "482916")

        // Code must be consumed immediately: status shows nil and reuse fails
        let statusAfterUse = manager.status(at: t0.addingTimeInterval(31.0))
        XCTAssertNil(statusAfterUse.activeCode)
        XCTAssertEqual(statusAfterUse.enteredDigitsCount, 0)

        let replayResult = manager.verify(proofVerifier: { $0 == "482916" }, at: t0.addingTimeInterval(31.0))
        XCTAssertEqual(replayResult, .invalid)
    }

    func testPersistentTokenCompatibilityDoesNotConsumeOneTimeCode() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        let manager = PairingManager(persistentToken: "KEYCHAIN-TOKEN-XYZ") {
            t0
        } codeGenerator: {
            "004219"
        }

        let otc = manager.generateOneTimeCode(at: t0)
        XCTAssertEqual(otc.code, "004219")

        // Authenticating with persistent token succeeds with usedOneTimeCode == false
        let persistentResult = manager.verify(proofVerifier: { $0 == "KEYCHAIN-TOKEN-XYZ" }, at: t0.addingTimeInterval(10.0))
        XCTAssertEqual(persistentResult, .accepted(usedOneTimeCode: false))

        // Active one-time code remains available for another device until used or expired
        XCTAssertEqual(manager.status(at: t0.addingTimeInterval(15.0)).activeCode, "004219")
        let otcResult = manager.verify(proofVerifier: { $0 == "004219" }, at: t0.addingTimeInterval(20.0))
        XCTAssertEqual(otcResult, .accepted(usedOneTimeCode: true))
    }

    func testBruteForceThreeFailureCooldownAndSuccessReset() {
        let clock = TestClock(Date(timeIntervalSince1970: 1_700_000_000))
        let manager = PairingManager(
            persistentToken: "VALID-TOKEN",
            clock: { clock.now() }
        )

        // Failures 1 and 2 return .invalid
        XCTAssertEqual(manager.verify(proofVerifier: { _ in false }), .invalid)
        XCTAssertEqual(manager.status().consecutiveFailures, 1)
        XCTAssertFalse(manager.status().isInCooldown)

        clock.advance(by: 1.0)
        XCTAssertEqual(manager.verify(proofVerifier: { _ in false }), .invalid)
        XCTAssertEqual(manager.status().consecutiveFailures, 2)

        // Failure 3 triggers 30s cooldown
        clock.advance(by: 1.0)
        let thirdResult = manager.verify(proofVerifier: { _ in false })
        XCTAssertEqual(thirdResult, .cooldown(retryAfterSeconds: 30))
        XCTAssertTrue(thirdResult.authFailureReason?.hasPrefix("pairing_cooldown:") == true)

        // Even a valid token is blocked during active cooldown without mutating failure count
        let duringCooldown = clock.now().addingTimeInterval(12.2)
        var verifierInvoked = false
        let blocked = manager.verify(
            proofVerifier: { token in
                verifierInvoked = true
                return token == "VALID-TOKEN"
            },
            at: duringCooldown
        )
        XCTAssertFalse(verifierInvoked)
        XCTAssertEqual(blocked, .cooldown(retryAfterSeconds: 18))
        XCTAssertEqual(manager.status(at: duringCooldown).consecutiveFailures, 3)
        XCTAssertTrue(manager.status(at: duringCooldown).isInCooldown)
        XCTAssertEqual(manager.status(at: duringCooldown).cooldownRemainingSeconds, 18)

        // Once 30s passes, valid auth succeeds and resets consecutiveFailures to 0
        clock.advance(by: 30.0)
        let accepted = manager.verify(proofVerifier: { $0 == "VALID-TOKEN" })
        XCTAssertEqual(accepted, .accepted(usedOneTimeCode: false))

        let cleanStatus = manager.status()
        XCTAssertEqual(cleanStatus.consecutiveFailures, 0)
        XCTAssertFalse(cleanStatus.isInCooldown)
        XCTAssertEqual(cleanStatus.cooldownRemainingSeconds, 0)
        XCTAssertFalse(cleanStatus.isLockedOut)
    }

    func testBruteForceTenFailureLockoutAndResetRecovery() throws {
        let clock = TestClock(Date(timeIntervalSince1970: 1_700_000_000))
        let manager = PairingManager(
            persistentToken: "VALID-TOKEN",
            clock: { clock.now() },
            codeGenerator: { "123456" }
        )
        _ = manager.generateOneTimeCode()

        // Drive 9 consecutive failures (advancing past 30s cooldown after each cooldown trigger)
        for attempt in 1...9 {
            let result = manager.verify(proofVerifier: { _ in false })
            if attempt < 3 {
                XCTAssertEqual(result, .invalid)
                clock.advance(by: 1.0)
            } else {
                XCTAssertEqual(result, .cooldown(retryAfterSeconds: 30))
                clock.advance(by: 30.0)
            }
        }
        XCTAssertFalse(manager.status().isLockedOut)
        XCTAssertEqual(manager.status().consecutiveFailures, 9)

        // 10th consecutive failure locks out pairing permanently until host resets
        let lockoutResult = manager.verify(proofVerifier: { _ in false })
        XCTAssertEqual(lockoutResult, .lockedOut)
        XCTAssertTrue(lockoutResult.authFailureReason?.hasPrefix("pairing_locked:") == true)

        // Even hours later with the valid persistent token, lockedOut remains active
        clock.advance(by: 3600.0)
        let muchLater = clock.now()
        var verifierCalled = false
        let stillLocked = manager.verify(
            proofVerifier: { token in
                verifierCalled = true
                return token == "VALID-TOKEN"
            },
            at: muchLater
        )
        XCTAssertFalse(verifierCalled)
        XCTAssertEqual(stillLocked, .lockedOut)

        // Status is Codable for JSON status output and reports lockedOut
        let lockedStatus = manager.status(at: muchLater)
        XCTAssertTrue(lockedStatus.isLockedOut)
        XCTAssertNil(lockedStatus.activeCode)
        XCTAssertEqual(lockedStatus.consecutiveFailures, 10)
        let encoded = try JSONEncoder().encode(lockedStatus)
        let decoded = try JSONDecoder().decode(PairingManager.PairingStatus.self, from: encoded)
        XCTAssertEqual(decoded, lockedStatus)

        // Host calls allowPairingAgain() / resetLockout() -> pairing recovers cleanly
        manager.allowPairingAgain()
        let recoveredStatus = manager.status(at: muchLater)
        XCTAssertFalse(recoveredStatus.isLockedOut)
        XCTAssertFalse(recoveredStatus.isInCooldown)
        XCTAssertEqual(recoveredStatus.consecutiveFailures, 0)

        let postResetAuth = manager.verify(proofVerifier: { $0 == "VALID-TOKEN" }, at: muchLater)
        XCTAssertEqual(postResetAuth, .accepted(usedOneTimeCode: false))
    }

    func testOneTimeCodeConcurrentSingleUseAtomicity() {
        let t0 = Date(timeIntervalSince1970: 1_700_000_000)
        let manager = PairingManager(
            persistentToken: "",
            config: PairingManager.Config(cooldownThreshold: 100, lockoutThreshold: 200),
            codeGenerator: { "777888" }
        )
        _ = manager.generateOneTimeCode(at: t0)

        let workers = 20
        let resultsLock = NSLock()
        var acceptedCount = 0
        let group = DispatchGroup()

        for _ in 0..<workers {
            group.enter()
            DispatchQueue.global(qos: .userInitiated).async {
                let res = manager.verify(proofVerifier: { $0 == "777888" }, at: t0.addingTimeInterval(5.0))
                if res == .accepted(usedOneTimeCode: true) {
                    resultsLock.lock()
                    acceptedCount += 1
                    resultsLock.unlock()
                }
                group.leave()
            }
        }

        group.wait()
        XCTAssertEqual(acceptedCount, 1, "Single-use one-time code must be consumed by exactly one caller")
    }
}
