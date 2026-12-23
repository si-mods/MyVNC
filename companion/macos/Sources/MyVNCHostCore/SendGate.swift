import Foundation

/// Limits how much unacknowledged data the host puts on a session's connection.
///
/// Everything travels over one TCP connection, so on a slow link pictures queue
/// in the send buffers and the delay grows without limit. The host sends a
/// `Ping` after a picture; the client's `Pong` shows that the picture arrived.
/// A window limits the pictures between capture and answer. It shrinks when an
/// answer is overdue and grows with each prompt one. As pictures differ in size,
/// the bytes in flight are limited too, to what the bitrate sends in the time an
/// answer may take. While the gate is closed the encoder holds the newest
/// picture instead of adding to the queue.
///
/// Model: `specs/tla/SendGate.tla`. Thread-safe.
final class SendGate: @unchecked Sendable {
    /// Time over the usual round trip after which an answer is overdue.
    static let videoSlack: TimeInterval = 0.12
    static let audioSlack: TimeInterval = 0.5
    /// Assumed round trip before the first answer.
    static let initialRoundTrip: TimeInterval = 0.5
    /// A closed gate opens after this long, so the picture never stops for good.
    static let timeLimit: TimeInterval = 2
    /// Half the life of the round-trip baseline, which follows a changed path.
    static let baselineLife: TimeInterval = 30
    static let audioPingInterval: TimeInterval = 0.1
    static let initialWindow = 8
    static let maxWindow = 128 // pictures: a second at 120 Hz
    /// The encoder may drop a picture without a word; forget it after this long.
    static let encodeLimit: TimeInterval = 1

    private struct Sent {
        let id: UInt64
        let at: TimeInterval
        let bytes: Int // 0 unless a picture

        var isPicture: Bool { bytes > 0 }
    }

    private let lock = NSLock()
    private var nextID: UInt64 = 1
    private var encoding: [TimeInterval] = [] // admission times of pictures not yet sent
    private var unanswered: [Sent] = []
    private var window = SendGate.initialWindow
    private var shrunkAt: UInt64 = 0 // the next ID at the last shrink
    private var kbps = 12_000
    private var startsAt = -TimeInterval.infinity
    private var hasAnswer = false
    private var baseline: TimeInterval?
    private var previousBaseline: TimeInterval?
    private var baselineAt: TimeInterval = 0
    private var lastSentAt = -TimeInterval.infinity

    static func now() -> TimeInterval { ProcessInfo.processInfo.systemUptime }

    /// Holds the first picture until the client has measured the link, so that it
    /// is not too large for it. The time limits the wait.
    func awaitBitrate(until time: TimeInterval) {
        lock.lock()
        startsAt = time
        lock.unlock()
    }

    /// Sets the video bitrate that the session aims for.
    func setBitrate(kbps: Int) {
        lock.lock()
        self.kbps = kbps
        startsAt = -.infinity
        lock.unlock()
    }

    /// Whether a picture may be encoded now. True counts it as in flight.
    func admitPicture(at now: TimeInterval = SendGate.now()) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        guard now >= startsAt else { return false }
        encoding.removeAll { now - $0 > Self.encodeLimit }
        if !isOpenLocked(now) {
            guard encoding.isEmpty, now - lastSentAt >= Self.timeLimit else { return false }
        }
        encoding.append(now)
        return true
    }

    private func isOpenLocked(_ now: TimeInterval) -> Bool {
        if silentLocked(now) { return true }
        if let oldest = unanswered.first, now - oldest.at > usualLocked + Self.videoSlack {
            shrinkLocked(oldest.id)
            return false
        }
        let bytes = unanswered.reduce(0) { $0 + $1.bytes }
        return inFlightLocked < window
            && Double(bytes) < Double(kbps) * 125 * (usualLocked + Self.videoSlack)
    }

    /// Records a picture handed to the connection; returns the ping to send after it.
    func pictureSent(bytes: Int, at now: TimeInterval = SendGate.now()) -> UInt64 {
        lock.lock()
        defer { lock.unlock() }
        if !encoding.isEmpty { encoding.removeFirst() }
        return recordLocked(now, bytes: max(bytes, 1))
    }

    /// Returns a ping that measures the round trip of an empty connection.
    func probeSent(at now: TimeInterval = SendGate.now()) -> UInt64 {
        lock.lock()
        defer { lock.unlock() }
        return recordLocked(now)
    }

    /// Whether sound may be sent. Late sound is dropped, not held.
    func allowsAudio(at now: TimeInterval = SendGate.now()) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        guard let oldest = unanswered.first, !silentLocked(now) else { return true }
        return now - oldest.at <= usualLocked + Self.audioSlack
    }

    /// Records sound handed to the connection; returns a ping when one is due.
    func audioSent(at now: TimeInterval = SendGate.now()) -> UInt64? {
        lock.lock()
        defer { lock.unlock() }
        guard now - (unanswered.last?.at ?? -.infinity) >= Self.audioPingInterval else { return nil }
        return recordLocked(now)
    }

    /// Records the client's answer, which covers every earlier ping too.
    func answered(_ id: UInt64, at now: TimeInterval = SendGate.now()) {
        lock.lock()
        defer { lock.unlock() }
        guard let index = unanswered.firstIndex(where: { $0.id == id }) else { return }
        let roundTrip = max(0, now - unanswered[index].at)
        let wasInFlight = inFlightLocked
        unanswered.removeFirst(index + 1)
        hasAnswer = true
        if baseline != nil, now - baselineAt >= Self.baselineLife {
            previousBaseline = baseline
            baseline = nil
        }
        if let current = baseline {
            baseline = min(current, roundTrip)
        } else {
            baseline = roundTrip
            baselineAt = now
        }
        let extra = roundTrip - usualLocked
        if extra > Self.videoSlack {
            shrinkLocked(id)
        } else if extra <= Self.videoSlack / 2, wasInFlight * 2 >= window {
            window = min(window + 1, Self.maxWindow)
        }
    }

    private var inFlightLocked: Int {
        encoding.count + unanswered.reduce(0) { $0 + ($1.isPicture ? 1 : 0) }
    }

    private var usualLocked: TimeInterval {
        [baseline, previousBaseline].compactMap { $0 }.min() ?? Self.initialRoundTrip
    }

    /// Without any answer for a while, the client may not answer pings at all.
    private func silentLocked(_ now: TimeInterval) -> Bool {
        guard !hasAnswer, let oldest = unanswered.first else { return false }
        return now - oldest.at >= Self.timeLimit
    }

    /// Halves the window, once for all that was in flight at the time.
    private func shrinkLocked(_ id: UInt64) {
        guard id >= shrunkAt else { return }
        window = max(1, min(window, inFlightLocked) / 2)
        shrunkAt = nextID
    }

    private func recordLocked(_ now: TimeInterval, bytes: Int = 0) -> UInt64 {
        let id = nextID
        nextID += 1
        if bytes > 0 { lastSentAt = now }
        // A client that never answers must not grow the list. The first entry
        // stays: it tells how long the client has been silent.
        if !hasAnswer, unanswered.count >= 256 { unanswered.remove(at: 1) }
        unanswered.append(Sent(id: id, at: now, bytes: bytes))
        return id
    }
}

/// Shrinks the pictures while the gate skips many. The encoder keeps its average
/// bitrate, so it would spend the share of the skipped pictures on the next one,
/// which then takes even longer to send. Not thread-safe: the capture queue owns it.
struct PictureBudget {
    static let period: TimeInterval = 0.5
    static let minPictures = 6
    static let minScale = 0.1

    /// Share of the bitrate that the encoder may use.
    private(set) var scale = 1.0
    private var captured = 0
    private var admitted = 0
    private var startedAt: TimeInterval?

    mutating func pictureCaptured() { captured += 1 }

    mutating func pictureAdmitted() { admitted += 1 }

    /// Ends a period when it is due. Returns whether `scale` changed.
    mutating func update(at now: TimeInterval = SendGate.now()) -> Bool {
        guard let start = startedAt else {
            startedAt = now
            return false
        }
        guard now - start >= Self.period, captured >= Self.minPictures else { return false }
        let share = Double(admitted) / Double(captured)
        (captured, admitted, startedAt) = (0, 0, now)
        let old = scale
        if share < 0.5 {
            scale = max(Self.minScale, scale * max(0.5, share * 2))
        } else if share > 0.8 {
            scale = min(1, scale * 1.15)
        }
        return scale != old
    }
}

/// The newest picture waiting for the gate; a newer one replaces it. Not
/// thread-safe: the capture queue owns it.
struct PictureHold<Picture> {
    private(set) var held: Picture?

    /// Returns the picture to encode now, or nil when it is held.
    mutating func offer(_ picture: Picture, open: Bool) -> Picture? {
        held = open ? nil : picture
        return open ? picture : nil
    }

    /// Returns the held picture once the gate is open.
    mutating func poll(open: Bool) -> Picture? {
        guard open, let picture = held else { return nil }
        held = nil
        return picture
    }

    mutating func clear() { held = nil }
}
