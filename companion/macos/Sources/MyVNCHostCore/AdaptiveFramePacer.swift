import Foundation

/// Pure, deterministic, `Sendable` adaptive frame-pacing and crisp-settled-frame
/// state machine modeled after Yosei ("Smooth up to 120 fps", "Light on your Mac:
/// 30 fps <-> 120 fps", "Crisp the moment you stop").
///
/// The pacer ramps capture rate down from `maxFPS` to `idleFPS` and `deepIdleFPS`
/// when user input and screen content are quiescent, immediately restores `maxFPS`
/// on new input or frame activity, and requests exactly one bitrate-boosted crisp
/// keyframe once the screen has settled for `settleDelaySeconds`.
public struct AdaptiveFramePacer: Equatable, Sendable {
    public enum PacingTier: String, Equatable, Sendable, Codable {
        case active
        case idle
        case deepIdle
    }

    public struct Config: Equatable, Sendable {
        public static let minConfigurableMaxFPS = 30
        public static let maxConfigurableMaxFPS = 120

        public let maxFPS: Int
        public let idleFPS: Int
        public let deepIdleFPS: Int
        public let idleAfterSeconds: TimeInterval
        public let deepIdleAfterSeconds: TimeInterval
        public let settleDelaySeconds: TimeInterval
        public let crispBitrateBoostFactor: Double
        public let maxBitrateKbps: Int

        public init(
            maxFPS: Int = 120,
            idleFPS: Int = 30,
            deepIdleFPS: Int = 15,
            idleAfterSeconds: TimeInterval = 3.0,
            deepIdleAfterSeconds: TimeInterval = 15.0,
            settleDelaySeconds: TimeInterval = 0.35,
            crispBitrateBoostFactor: Double = 1.5,
            maxBitrateKbps: Int = 40_000
        ) {
            let clampedMaxFPS = min(max(maxFPS, Self.minConfigurableMaxFPS), Self.maxConfigurableMaxFPS)
            let clampedIdleFPS = min(max(idleFPS, 1), clampedMaxFPS)
            let clampedDeepIdleFPS = min(max(deepIdleFPS, 1), clampedIdleFPS)
            let clampedIdleAfter = max(0.1, idleAfterSeconds)
            let clampedDeepIdleAfter = max(clampedIdleAfter, deepIdleAfterSeconds)
            let clampedSettleDelay = max(0.05, settleDelaySeconds)
            let clampedBoost = max(1.0, crispBitrateBoostFactor)
            let clampedMaxBitrate = max(500, maxBitrateKbps)

            self.maxFPS = clampedMaxFPS
            self.idleFPS = clampedIdleFPS
            self.deepIdleFPS = clampedDeepIdleFPS
            self.idleAfterSeconds = clampedIdleAfter
            self.deepIdleAfterSeconds = clampedDeepIdleAfter
            self.settleDelaySeconds = clampedSettleDelay
            self.crispBitrateBoostFactor = clampedBoost
            self.maxBitrateKbps = clampedMaxBitrate
        }
    }

    public struct PacerAction: Equatable, Sendable {
        /// Non-nil only when the target capture FPS transitions to a new value.
        public let targetFPS: Int?
        /// True on the single tick where the screen transitions into a crisp settled state.
        public let requestCrispKeyframe: Bool
        /// Bitrate multiplier to apply for this action (`1.0` normally, `crispBitrateBoostFactor` on crisp keyframe).
        public let bitrateMultiplier: Double

        public static let none = PacerAction(
            targetFPS: nil,
            requestCrispKeyframe: false,
            bitrateMultiplier: 1.0
        )

        public init(
            targetFPS: Int? = nil,
            requestCrispKeyframe: Bool = false,
            bitrateMultiplier: Double = 1.0
        ) {
            self.targetFPS = targetFPS
            self.requestCrispKeyframe = requestCrispKeyframe
            self.bitrateMultiplier = max(1.0, bitrateMultiplier)
        }

        /// Computes the target encoder bitrate in kbps after applying `bitrateMultiplier`,
        /// clamped to `maxBitrateKbps`.
        public func boostedBitrateKbps(baseBitrateKbps: Int, maxBitrateKbps: Int) -> Int {
            let safeMax = max(1, maxBitrateKbps)
            let safeBase = max(1, baseBitrateKbps)
            let scaled = Int((Double(safeBase) * bitrateMultiplier).rounded())
            return min(scaled, safeMax)
        }
    }

    private static let timeEpsilon: TimeInterval = 1e-6

    public private(set) var config: Config
    public private(set) var lastInputTime: Date
    public private(set) var lastContentChangeTime: Date
    public private(set) var currentTargetFPS: Int
    public private(set) var settledKeyframePending: Bool
    public private(set) var crispFrameSentForCurrentSettle: Bool

    public init(config: Config = Config(), now: Date = Date()) {
        self.config = config
        self.lastInputTime = now
        self.lastContentChangeTime = now
        self.currentTargetFPS = config.maxFPS
        self.settledKeyframePending = false
        self.crispFrameSentForCurrentSettle = true
    }

    public init(
        maxFPS: Int = 120,
        idleFPS: Int = 30,
        deepIdleFPS: Int = 15,
        idleAfterSeconds: TimeInterval = 3.0,
        deepIdleAfterSeconds: TimeInterval = 15.0,
        settleDelaySeconds: TimeInterval = 0.35,
        crispBitrateBoostFactor: Double = 1.5,
        maxBitrateKbps: Int = 40_000,
        now: Date = Date()
    ) {
        self.init(
            config: Config(
                maxFPS: maxFPS,
                idleFPS: idleFPS,
                deepIdleFPS: deepIdleFPS,
                idleAfterSeconds: idleAfterSeconds,
                deepIdleAfterSeconds: deepIdleAfterSeconds,
                settleDelaySeconds: settleDelaySeconds,
                crispBitrateBoostFactor: crispBitrateBoostFactor,
                maxBitrateKbps: maxBitrateKbps
            ),
            now: now
        )
    }

    /// Timestamp of the most recent user input or changed screen frame.
    public var lastActivityTime: Date {
        max(lastInputTime, lastContentChangeTime)
    }

    /// Current pacing tier corresponding to `currentTargetFPS`.
    public var currentTier: PacingTier {
        if currentTargetFPS >= config.maxFPS {
            return .active
        }
        if currentTargetFPS <= config.deepIdleFPS && config.deepIdleFPS < config.idleFPS {
            return .deepIdle
        }
        if currentTargetFPS <= config.idleFPS {
            return .idle
        }
        return .active
    }

    /// Records pointer, scroll, keyboard, or touch input from the remote client.
    /// Immediately restores `maxFPS` and cancels any pending settle countdown.
    @discardableResult
    public mutating func recordUserInput(at now: Date = Date()) -> PacerAction {
        if now > lastInputTime {
            lastInputTime = now
        }
        settledKeyframePending = false
        crispFrameSentForCurrentSettle = false

        let changedFPS: Int?
        if currentTargetFPS != config.maxFPS {
            currentTargetFPS = config.maxFPS
            changedFPS = config.maxFPS
        } else {
            changedFPS = nil
        }

        return PacerAction(
            targetFPS: changedFPS,
            requestCrispKeyframe: false,
            bitrateMultiplier: 1.0
        )
    }

    /// Records whether a newly captured frame contained visual content changes.
    /// Changed frames restore `maxFPS` and reset the settle cycle; unchanged frames
    /// advance the settle and idle timers deterministically.
    @discardableResult
    public mutating func recordFrameActivity(changed: Bool, at now: Date = Date()) -> PacerAction {
        if changed {
            if now > lastContentChangeTime {
                lastContentChangeTime = now
            }
            settledKeyframePending = false
            crispFrameSentForCurrentSettle = false

            let changedFPS: Int?
            if currentTargetFPS != config.maxFPS {
                currentTargetFPS = config.maxFPS
                changedFPS = config.maxFPS
            } else {
                changedFPS = nil
            }

            return PacerAction(
                targetFPS: changedFPS,
                requestCrispKeyframe: false,
                bitrateMultiplier: 1.0
            )
        }

        return tick(at: now)
    }

    /// Evaluates idle FPS step-down and crisp-settled keyframe emission at `now`.
    /// Never emits more than one crisp keyframe per quiet period until new input
    /// or content change occurs.
    @discardableResult
    public mutating func tick(at now: Date = Date()) -> PacerAction {
        let elapsed = max(0.0, now.timeIntervalSince(lastActivityTime))

        let desiredFPS: Int
        if elapsed + Self.timeEpsilon >= config.deepIdleAfterSeconds {
            desiredFPS = config.deepIdleFPS
        } else if elapsed + Self.timeEpsilon >= config.idleAfterSeconds {
            desiredFPS = config.idleFPS
        } else {
            desiredFPS = config.maxFPS
        }

        let changedFPS: Int?
        if desiredFPS != currentTargetFPS {
            currentTargetFPS = desiredFPS
            changedFPS = desiredFPS
        } else {
            changedFPS = nil
        }

        var requestCrisp = false
        var multiplier = 1.0

        if !crispFrameSentForCurrentSettle {
            if elapsed + Self.timeEpsilon >= config.settleDelaySeconds {
                requestCrisp = true
                multiplier = config.crispBitrateBoostFactor
                crispFrameSentForCurrentSettle = true
                settledKeyframePending = false
            } else {
                settledKeyframePending = true
            }
        } else {
            settledKeyframePending = false
        }

        return PacerAction(
            targetFPS: changedFPS,
            requestCrispKeyframe: requestCrisp,
            bitrateMultiplier: multiplier
        )
    }

    /// Dynamically updates `maxFPS` (e.g. after client `ConfigureDisplay`) and re-clamps tiers.
    @discardableResult
    public mutating func updateMaxFPS(_ newMaxFPS: Int, at now: Date = Date()) -> PacerAction {
        config = Config(
            maxFPS: newMaxFPS,
            idleFPS: config.idleFPS,
            deepIdleFPS: config.deepIdleFPS,
            idleAfterSeconds: config.idleAfterSeconds,
            deepIdleAfterSeconds: config.deepIdleAfterSeconds,
            settleDelaySeconds: config.settleDelaySeconds,
            crispBitrateBoostFactor: config.crispBitrateBoostFactor,
            maxBitrateKbps: config.maxBitrateKbps
        )
        return tick(at: now)
    }

    /// Resets pacing state to active `maxFPS` with no pending settle.
    public mutating func reset(at now: Date = Date()) {
        lastInputTime = now
        lastContentChangeTime = now
        currentTargetFPS = config.maxFPS
        settledKeyframePending = false
        crispFrameSentForCurrentSettle = true
    }

    /// Computes the boosted bitrate in kbps for `action`, clamped to `config.maxBitrateKbps`.
    public func effectiveBitrateKbps(baseBitrateKbps: Int, for action: PacerAction) -> Int {
        action.boostedBitrateKbps(baseBitrateKbps: baseBitrateKbps, maxBitrateKbps: config.maxBitrateKbps)
    }
}
