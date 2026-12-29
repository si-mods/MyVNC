// SPDX-License-Identifier: GPL-2.0-or-later

import Foundation
import Security

/// Thread-safe pairing and brute-force protection manager modeled after Yosei.
///
/// Supports both:
/// 1. A persistent configured pairing token (existing Keychain/config token), always
///    accepted when non-empty and not in cooldown/lockout.
/// 2. On-demand 6-digit numeric one-time pairing codes generated via `SecRandomCopyBytes`,
///    valid for 2 minutes (120 s) and single-use (consumed on first successful auth).
///
/// Brute-force policy:
/// - After 3 consecutive failed attempts: temporary 30-second cooldown.
/// - After 10 consecutive failed attempts: locked out until the host explicitly calls
///   `resetLockout()` / `allowPairingAgain()`.
/// - Any successful authentication resets `consecutiveFailures` to 0 and clears cooldown.
public final class PairingManager: @unchecked Sendable {
    public struct Config: Equatable, Sendable {
        public let oneTimeCodeTTL: TimeInterval
        public let cooldownThreshold: Int
        public let cooldownDuration: TimeInterval
        public let lockoutThreshold: Int

        public init(
            oneTimeCodeTTL: TimeInterval = 120.0,
            cooldownThreshold: Int = 3,
            cooldownDuration: TimeInterval = 30.0,
            lockoutThreshold: Int = 10
        ) {
            let safeCooldownThreshold = max(1, cooldownThreshold)
            let safeLockoutThreshold = max(safeCooldownThreshold + 1, lockoutThreshold)
            self.oneTimeCodeTTL = max(1.0, oneTimeCodeTTL)
            self.cooldownThreshold = safeCooldownThreshold
            self.cooldownDuration = max(1.0, cooldownDuration)
            self.lockoutThreshold = safeLockoutThreshold
        }
    }

    public struct OneTimeCode: Equatable, Sendable, Codable {
        public let code: String
        public let createdAt: Date
        public let expiresAt: Date

        public init(code: String, createdAt: Date, expiresAt: Date) {
            self.code = code
            self.createdAt = createdAt
            self.expiresAt = expiresAt
        }

        public func isExpired(at now: Date) -> Bool {
            now >= expiresAt
        }

        public func remainingSeconds(at now: Date) -> Int {
            let delta = expiresAt.timeIntervalSince(now)
            guard delta > 0 else { return 0 }
            return Int(ceil(delta))
        }
    }

    public enum VerificationResult: Equatable, Sendable {
        case accepted(usedOneTimeCode: Bool)
        case invalid
        case cooldown(retryAfterSeconds: Int)
        case lockedOut

        /// Wire-compatible `AuthResult.reason` string matching the MYC1 Go client parser
        /// (`pairing_cooldown:` / `pairing_locked:` prefixes).
        public var authFailureReason: String? {
            switch self {
            case .accepted:
                return nil
            case .invalid:
                return "invalid token"
            case .cooldown(let retryAfterSeconds):
                return "pairing_cooldown: too many failed attempts; retry in \(retryAfterSeconds)s"
            case .lockedOut:
                return "pairing_locked: pairing locked after too many failed attempts; allow pairing again on Mac host"
            }
        }
    }

    public struct PairingStatus: Equatable, Sendable, Codable {
        public let hasPersistentToken: Bool
        public let activeCode: String?
        public let activeCodeExpiresAt: Date?
        public let activeCodeRemainingSeconds: Int
        public let enteredDigitsCount: Int
        public let consecutiveFailures: Int
        public let isInCooldown: Bool
        public let cooldownRemainingSeconds: Int
        public let isLockedOut: Bool

        public init(
            hasPersistentToken: Bool,
            activeCode: String?,
            activeCodeExpiresAt: Date?,
            activeCodeRemainingSeconds: Int,
            enteredDigitsCount: Int,
            consecutiveFailures: Int,
            isInCooldown: Bool,
            cooldownRemainingSeconds: Int,
            isLockedOut: Bool
        ) {
            self.hasPersistentToken = hasPersistentToken
            self.activeCode = activeCode
            self.activeCodeExpiresAt = activeCodeExpiresAt
            self.activeCodeRemainingSeconds = activeCodeRemainingSeconds
            self.enteredDigitsCount = enteredDigitsCount
            self.consecutiveFailures = consecutiveFailures
            self.isInCooldown = isInCooldown
            self.cooldownRemainingSeconds = cooldownRemainingSeconds
            self.isLockedOut = isLockedOut
        }
    }

    public static let oneTimeCodeDigitCount = 6

    private let lock = NSLock()
    private let config: Config
    private let clock: @Sendable () -> Date
    private let codeGenerator: @Sendable () -> String

    private var _persistentToken: String
    private var activeOneTimeCode: OneTimeCode?
    private var enteredDigitsCount: Int = 0
    private var consecutiveFailures: Int = 0
    private var cooldownUntil: Date?
    private var isLockedOut: Bool = false

    public init(
        persistentToken: String = "",
        config: Config = Config(),
        clock: @escaping @Sendable () -> Date = { Date() },
        codeGenerator: @escaping @Sendable () -> String = { PairingManager.generateSecureSixDigitCode() }
    ) {
        self._persistentToken = persistentToken
        self.config = config
        self.clock = clock
        self.codeGenerator = codeGenerator
    }

    /// Current persistent pairing token (may be empty if only one-time codes are used).
    public var persistentToken: String {
        lock.lock()
        defer { lock.unlock() }
        return _persistentToken
    }

    /// Updates the persistent pairing token thread-safely.
    public func updatePersistentToken(_ token: String) {
        lock.lock()
        defer { lock.unlock() }
        _persistentToken = token
    }

    /// Updates optional UI helper state tracking how many digits the peer has entered (clamped to `0...6`).
    public func setEnteredDigitsCount(_ count: Int) {
        lock.lock()
        defer { lock.unlock() }
        enteredDigitsCount = min(max(0, count), Self.oneTimeCodeDigitCount)
    }

    /// Invalidates any currently active one-time pairing code.
    public func clearOneTimeCode() {
        lock.lock()
        defer { lock.unlock() }
        activeOneTimeCode = nil
        enteredDigitsCount = 0
    }

    /// Generates and activates a fresh 6-digit numeric one-time pairing code valid for `config.oneTimeCodeTTL` (default 120s).
    @discardableResult
    public func generateOneTimeCode() -> OneTimeCode {
        generateOneTimeCode(at: clock())
    }

    /// Generates and activates a fresh 6-digit numeric one-time pairing code at an explicit timestamp.
    @discardableResult
    public func generateOneTimeCode(at now: Date) -> OneTimeCode {
        let codeValue = codeGenerator()
        let entry = OneTimeCode(
            code: codeValue,
            createdAt: now,
            expiresAt: now.addingTimeInterval(config.oneTimeCodeTTL)
        )
        lock.lock()
        activeOneTimeCode = entry
        enteredDigitsCount = 0
        lock.unlock()
        return entry
    }

    /// Verifies an incoming authentication proof using the configured injectable clock.
    ///
    /// - Parameter proofVerifier: Closure returning `true` when the given candidate secret
    ///   matches the client's HMAC proof. Must not re-enter `PairingManager`.
    public func verify(proofVerifier: (String) -> Bool) -> VerificationResult {
        verify(proofVerifier: proofVerifier, at: clock())
    }

    /// Verifies an incoming authentication proof at `now`.
    ///
    /// Checks the persistent token first (if non-empty), then the active one-time code
    /// (if present and unexpired). Updates failure counters, enforces cooldown/lockout,
    /// and immediately consumes the one-time code on match.
    ///
    /// - Parameters:
    ///   - proofVerifier: Closure returning `true` when the given candidate secret matches.
    ///     Must not re-enter `PairingManager`.
    ///   - now: Timestamp used to evaluate expiry and cooldown windows.
    public func verify(proofVerifier: (String) -> Bool, at now: Date) -> VerificationResult {
        verifyWithMatchedSecret(proofVerifier: proofVerifier, at: now).result
    }

    /// Same as `verify(proofVerifier:at:)`, additionally returning the matched secret so
    /// callers (e.g. `CompanionServer`) can compute `computeServerProof(token:...)` even
    /// after a single-use one-time code has been consumed.
    public func verifyWithMatchedSecret(
        proofVerifier: (String) -> Bool,
        at now: Date? = nil
    ) -> (result: VerificationResult, matchedSecret: String?) {
        let timestamp = now ?? clock()

        lock.lock()
        defer { lock.unlock() }

        if isLockedOut {
            return (.lockedOut, nil)
        }

        if let until = cooldownUntil {
            if timestamp < until {
                let remaining = max(1, Int(ceil(until.timeIntervalSince(timestamp))))
                return (.cooldown(retryAfterSeconds: remaining), nil)
            }
            cooldownUntil = nil
        }

        // 1. Check persistent configured token first (when non-empty).
        if !_persistentToken.isEmpty, proofVerifier(_persistentToken) {
            let matched = _persistentToken
            consecutiveFailures = 0
            cooldownUntil = nil
            return (.accepted(usedOneTimeCode: false), matched)
        }

        // 2. Check active one-time code if present and unexpired.
        if let active = activeOneTimeCode {
            if active.isExpired(at: timestamp) {
                activeOneTimeCode = nil
                enteredDigitsCount = 0
            } else if proofVerifier(active.code) {
                let matched = active.code
                activeOneTimeCode = nil
                enteredDigitsCount = 0
                consecutiveFailures = 0
                cooldownUntil = nil
                return (.accepted(usedOneTimeCode: true), matched)
            }
        }

        // 3. Authentication failed — apply Yosei brute-force policy.
        consecutiveFailures += 1

        if consecutiveFailures >= config.lockoutThreshold {
            isLockedOut = true
            cooldownUntil = nil
            activeOneTimeCode = nil
            enteredDigitsCount = 0
            return (.lockedOut, nil)
        }

        if consecutiveFailures >= config.cooldownThreshold {
            cooldownUntil = timestamp.addingTimeInterval(config.cooldownDuration)
            let retryAfter = max(1, Int(ceil(config.cooldownDuration)))
            return (.cooldown(retryAfterSeconds: retryAfter), nil)
        }

        return (.invalid, nil)
    }

    /// Explicitly clears lockout, cooldown, and consecutive failure counters (host action).
    public func resetLockout() {
        lock.lock()
        defer { lock.unlock() }
        consecutiveFailures = 0
        cooldownUntil = nil
        isLockedOut = false
    }

    /// Semantic alias for `resetLockout()` matching Yosei's "Allow Pairing Again" host action.
    public func allowPairingAgain() {
        resetLockout()
    }

    /// Returns a `Codable`/`Sendable` status snapshot using the configured injectable clock.
    public func status() -> PairingStatus {
        status(at: clock())
    }

    /// Returns a `Codable`/`Sendable` status snapshot at `now` for JSON status & UI display.
    public func status(at now: Date) -> PairingStatus {
        lock.lock()
        defer { lock.unlock() }

        let liveCode: OneTimeCode?
        if let active = activeOneTimeCode, !active.isExpired(at: now) {
            liveCode = active
        } else {
            liveCode = nil
        }

        let inCooldown: Bool
        let cooldownRemaining: Int
        if !isLockedOut, let until = cooldownUntil, now < until {
            inCooldown = true
            cooldownRemaining = max(1, Int(ceil(until.timeIntervalSince(now))))
        } else {
            inCooldown = false
            cooldownRemaining = 0
        }

        return PairingStatus(
            hasPersistentToken: !_persistentToken.isEmpty,
            activeCode: liveCode?.code,
            activeCodeExpiresAt: liveCode?.expiresAt,
            activeCodeRemainingSeconds: liveCode?.remainingSeconds(at: now) ?? 0,
            enteredDigitsCount: liveCode != nil ? enteredDigitsCount : 0,
            consecutiveFailures: consecutiveFailures,
            isInCooldown: inCooldown,
            cooldownRemainingSeconds: cooldownRemaining,
            isLockedOut: isLockedOut
        )
    }

    /// Generates an unbiased cryptographically random 6-digit zero-padded numeric string
    /// (`"000000"` .. `"999999"`) using `SecRandomCopyBytes`.
    public static func generateSecureSixDigitCode() -> String {
        let range: UInt32 = 1_000_000
        let limit = UInt32.max - (UInt32.max % range)
        var value: UInt32 = 0

        for _ in 0..<64 {
            let status = withUnsafeMutableBytes(of: &value) { rawBuf in
                SecRandomCopyBytes(kSecRandomDefault, rawBuf.count, rawBuf.baseAddress!)
            }
            if status == errSecSuccess {
                if value < limit {
                    return String(format: "%06u", value % range)
                }
            } else {
                break
            }
        }

        var rng = SystemRandomNumberGenerator()
        let fallback = UInt32.random(in: 0..<range, using: &rng)
        return String(format: "%06u", fallback)
    }
}
