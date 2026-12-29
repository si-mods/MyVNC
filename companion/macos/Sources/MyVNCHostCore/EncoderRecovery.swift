// SPDX-License-Identifier: GPL-2.0-or-later

import Foundation

/// Notices a video encoder that stopped giving pictures, and picks the next one.
///
/// VideoToolbox can go silent without an error, as after a GPU reset. A picture
/// without an answer for `silence` means a new session. When the hardware fails
/// again soon after, the software encoder takes over, and the hardware is tried
/// again later, at growing intervals. Each session has an epoch: a late picture
/// of an earlier session refers to pictures the client will not have, and is
/// dropped.
///
/// Model: `specs/tla/EncoderRecovery.tla`. Not thread-safe.
struct EncoderRecovery {
    enum Mode: Equatable { case hardware, software }

    static let silence: TimeInterval = 2
    /// Hardware that fails within this time of a restart counts as broken.
    static let relapse: TimeInterval = 10
    static let firstProbe: TimeInterval = 30
    static let lastProbe: TimeInterval = 600
    /// Between two attempts when an encoder cannot even be created.
    static let retry: TimeInterval = 0.5

    private(set) var mode = Mode.hardware
    private(set) var epoch = 1
    private var pending: [TimeInterval] = []
    private var restartedAt = -TimeInterval.infinity
    private var softwareSince: TimeInterval = 0
    private var probeAfter = Self.firstProbe

    mutating func submitted(at now: TimeInterval) { pending.append(now) }

    /// Records an answer for one picture, also one the encoder chose to drop.
    /// Returns false for an answer of an earlier session.
    mutating func answered(epoch: Int, at now: TimeInterval) -> Bool {
        guard epoch == self.epoch else { return false }
        if !pending.isEmpty { pending.removeFirst() }
        if mode == .hardware, now - restartedAt > Self.relapse { probeAfter = Self.firstProbe }
        return true
    }

    /// Records that the encoder refused a picture or could not be created: a
    /// restart is due after `retry`.
    mutating func failed(at now: TimeInterval) {
        // Refused pictures may follow each other closely: keep the earliest.
        pending = [min(pending.first ?? now, now - Self.silence + Self.retry)]
    }

    var isWaiting: Bool { !pending.isEmpty }
    /// Pictures in the encoder.
    var waiting: Int { pending.count }

    /// Whether a new session is due.
    func needsRestart(at now: TimeInterval) -> Bool {
        if let oldest = pending.first, now - oldest >= Self.silence { return true }
        return mode == .software && now - softwareSince >= probeAfter
    }

    /// Starts the next epoch and returns the encoder to use in it.
    mutating func restart(at now: TimeInterval) -> Mode {
        let failed = pending.first.map { now - $0 >= Self.silence } ?? false
        switch mode {
        case .hardware where now - restartedAt < Self.relapse:
            mode = .software
            softwareSince = now
        case .hardware:
            break
        case .software:
            if !failed { probeAfter = min(probeAfter * 2, Self.lastProbe) }
            mode = .hardware
        }
        restart()
        restartedAt = now
        return mode
    }

    /// Starts the next epoch for a session made for another reason.
    mutating func restart() {
        epoch += 1
        pending = []
    }
}

/// Plans the extra encodings of a picture that stopped changing. Each builds on
/// the one before, so the picture gets sharper for little data; a keyframe would
/// cost far more and look worse. Not thread-safe: the capture queue owns it.
struct StillRefiner {
    static let passes = 10
    static let interval: TimeInterval = 0.1
    /// Raises the bitrate for a pass. More than this only makes them larger.
    static let boost = 2.0

    private(set) var left = 0

    /// Records a new picture. A small change, as a blinking cursor, needs little.
    mutating func changed(share: Double) {
        let needed = Int((Double(Self.passes) * min(max(share, 0), 1)).rounded(.up))
        left = min(Self.passes, left + max(1, needed))
    }

    mutating func passDone() { left = max(0, left - 1) }
}
