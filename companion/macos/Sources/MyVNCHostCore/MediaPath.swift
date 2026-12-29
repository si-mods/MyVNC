// SPDX-License-Identifier: GPL-2.0-or-later

import CryptoKit
import Darwin
import Foundation

/// Pictures and sound over encrypted UDP. See `companion/media.go` for the
/// protocol and `specs/tla/MediaPath.tla` for the model.
enum MediaWire {
    static let maxDatagram = 1200 // fits a tunnel of the usual size
    static let headerSize = 12 // session, counter
    static let tagSize = 16
    static let maxPlain = maxDatagram - headerSize - tagSize
    static let pieceHeader = 10
    static let maxPiece = maxPlain - pieceHeader
    static let overhead = maxDatagram - maxPiece

    static let piece: UInt8 = 1
    static let tip: UInt8 = 2
    static let probe: UInt8 = 3
    static let status: UInt8 = 4
    static let train: UInt8 = 5
    static let parity: UInt8 = 6
    static let parityHeader = 12
    /// Enough to time a fast link, and 0.3 s of a 1 Mbit/s one.
    static let trainLength: UInt8 = 32
}

/// Encrypts datagrams of one direction. The counter is the nonce, so each
/// direction has its own key. Not thread-safe.
struct MediaSeal {
    private let key: SymmetricKey
    private let session: UInt32
    private(set) var counter: UInt64 = 0

    init(key: Data, session: UInt32) {
        self.key = SymmetricKey(data: key)
        self.session = session
    }

    mutating func seal(_ plain: Data) -> Data? {
        counter += 1
        var w = ByteWriter(capacity: MediaWire.maxDatagram)
        w.writeUInt32(session)
        w.writeUInt64(counter)
        let header = w.data
        guard let nonce = Self.nonce(header),
              let box = try? AES.GCM.seal(plain, using: key, nonce: nonce, authenticating: header) else { return nil }
        return header + box.ciphertext + box.tag
    }

    func open(_ datagram: Data) -> (counter: UInt64, plain: Data)? {
        let datagram = Data(datagram)
        guard datagram.count >= MediaWire.headerSize + MediaWire.tagSize else { return nil }
        let header = datagram.prefix(MediaWire.headerSize)
        var r = ByteReader(header)
        guard let id = try? r.readUInt32(), id == session, let counter = try? r.readUInt64(),
              let nonce = Self.nonce(header),
              let box = try? AES.GCM.SealedBox(
                  nonce: nonce,
                  ciphertext: datagram.dropFirst(MediaWire.headerSize).dropLast(MediaWire.tagSize),
                  tag: datagram.suffix(MediaWire.tagSize)
              ),
              let plain = try? AES.GCM.open(box, using: key, authenticating: header) else { return nil }
        return (counter, plain)
    }

    private static func nonce(_ header: Data) -> AES.GCM.Nonce? {
        try? AES.GCM.Nonce(data: Data(count: 4) + header.suffix(8))
    }
}

/// What the client received, and what it asks for again.
struct MediaReport: Equatable {
    struct Ask: Equatable {
        var stream: UInt8
        var number: UInt32
        var first: UInt16
        var count: UInt16 // 0 for the whole item
    }

    var echo: UInt64
    var highest: UInt64
    var videoDone: UInt32
    var audioDone: UInt32
    var asks: [Ask]
    /// Datagrams received; nil from a client without parity.
    var received: UInt64?

    /// Decodes a datagram's content, type included.
    init?(_ plain: Data) {
        var r = ByteReader(plain)
        do {
            guard try r.readUInt8() == MediaWire.status else { return nil }
            echo = try r.readUInt64()
            highest = try r.readUInt64()
            videoDone = try r.readUInt32()
            audioDone = try r.readUInt32()
            asks = []
            for _ in 0..<(try r.readUInt8()) {
                asks.append(Ask(
                    stream: try r.readUInt8(), number: try r.readUInt32(),
                    first: try r.readUInt16(), count: try r.readUInt16()
                ))
            }
            received = try? r.readUInt64()
        } catch {
            return nil
        }
    }
}

/// Chooses the path. UDP is used once a probe, a datagram of full size, came
/// back in a report, and given up when reports stop or say that nothing arrives.
struct MediaPath {
    static let silence: TimeInterval = 1
    static let firstRetry: TimeInterval = 5
    static let lastRetry: TimeInterval = 300
    /// UDP that worked for this long starts over with `firstRetry`.
    static let stable: TimeInterval = 60

    private(set) var onUDP = false
    private var probe: UInt64 = 0 // the outstanding one, 0 for none
    private var retry = MediaPath.firstRetry
    private var retryAt = -TimeInterval.infinity
    private var upAt: TimeInterval = 0
    private var reportAt: TimeInterval = 0
    /// Datagrams sent and not reported yet: counter and time, at most one for
    /// each `mark` interval.
    private var marks: [(counter: UInt64, at: TimeInterval)] = []

    /// The lowest round trip of late; rises slowly, to follow a changed way.
    private(set) var roundTrip: TimeInterval = 0

    enum Step: Equatable { case none, probe(UInt64), up }

    mutating func reported(_ report: MediaReport, at now: TimeInterval) -> Step {
        reportAt = now
        if let mark = marks.last(where: { $0.counter <= report.highest }) {
            let sample = now - mark.at
            roundTrip = roundTrip == 0 ? sample : min(sample, roundTrip + 0.0005)
        }
        marks.removeAll { $0.counter <= report.highest }
        guard !onUDP, now >= retryAt else { return .none }
        if probe != 0, report.echo == probe {
            (onUDP, probe, upAt) = (true, 0, now)
            marks = []
            return .up
        }
        if probe == 0 { probe = UInt64.random(in: 1...UInt64.max) }
        return .probe(probe)
    }

    mutating func sent(_ counter: UInt64, at now: TimeInterval) {
        if let last = marks.last, now - last.at < 0.05 { return }
        marks.append((counter, now))
    }

    /// Returns true when UDP must be given up.
    mutating func failed(at now: TimeInterval) -> Bool {
        guard onUDP else { return false }
        let unheard = marks.first.map { now - $0.at > Self.silence } ?? false
        guard now - reportAt > Self.silence || unheard else { return false }
        if now - upAt >= Self.stable { retry = Self.firstRetry }
        onUDP = false
        retryAt = now + retry
        retry = min(retry * 2, Self.lastRetry)
        return true
    }
}

/// Spreads datagrams over time: a large picture sent at once overflows the
/// buffers on the way.
struct MediaPacer {
    static let burst: TimeInterval = 0.004
    static let minBurst = 24_000.0
    static let window: TimeInterval = 0.1
    static let overload = 0.25 // share lost that no radio link loses for long
    static let collapse = 0.4 // share lost that proves it without a queue
    static let minLimit = 40_000.0

    private var bytesPerSecond = 6_000_000.0
    private var tokens = MediaPacer.minBurst
    private var at: TimeInterval = 0

    /// What the way carries, while it loses much of what is sent. Nil without a limit.
    private(set) var limit: Double?
    private var lastLimit = 0.0
    private var limitedAt = -TimeInterval.infinity
    private var highest: UInt64 = 0, received: UInt64 = 0
    private var reportedAt: TimeInterval = 0
    private var waited = false // since then: without it the way could carry more

    /// A link that became slower loses most of what comes at the old pace, the
    /// repeated datagrams included. Go down to what arrives at once; the client
    /// can tell the new bitrate only after whole pictures.
    ///
    /// `late`: a picture is overdue, so the way was busy even if the pacer was not.
    mutating func reported(highest: UInt64, received: UInt64, late: Bool = false, at now: TimeInterval) {
        guard now - reportedAt >= Self.window, highest >= self.highest + 40, received >= self.received else { return }
        let sent = Double(highest - self.highest), got = min(sent, Double(received - self.received))
        let time = now - reportedAt
        let first = self.highest == 0, full = waited || late || sent - got > sent * Self.collapse
        waited = false
        (self.highest, self.received, reportedAt) = (highest, received, now)
        if first || time > 1 { return }
        if sent - got > sent * Self.overload {
            guard full else { return }
            // The way was not full all the time, so this can be far too low. A
            // way that did get that slow is followed a step at a time.
            let least = now - limitedAt < 5 ? lastLimit / 2 : 0
            let new = max(got * Double(MediaWire.maxDatagram) / time * 0.9, least, Self.minLimit)
            (limit, lastLimit, limitedAt) = (new, new, now)
        } else if let limit, sent - got < sent * 0.05 {
            // Without use there is no loss either, which proves little.
            let used = got * Double(MediaWire.maxDatagram) / time > limit * 0.6
            let next = limit * (used ? 1.08 : 1.01)
            self.limit = next > bytesPerSecond ? nil : next
            (lastLimit, limitedAt) = (limit, now)
        }
    }

    mutating func forgetLimit() { limit = nil }

    /// The way carries far less than what was meant for it. On one that is only
    /// narrow, a new keyframe costs more than the pictures it replaces.
    var collapsed: Bool { limit.map { $0 < bytesPerSecond / 2 } ?? false }

    /// Pictures differ in size, so the pace is well above the video bitrate. On a
    /// narrow link the bitrate is close to what it carries, and a faster pace
    /// only overflows the queue in front of it.
    mutating func setBitrate(kbps: Int) {
        bytesPerSecond = Double(kbps < 8000 ? kbps * 3 / 2 : kbps * 4) * 125
    }

    mutating func take(_ bytes: Int, at now: TimeInterval) -> Bool {
        let rate = min(bytesPerSecond, limit ?? .infinity)
        tokens = min(tokens + max(0, now - at) * rate, limit == nil ? max(Self.minBurst, rate * Self.burst) : 4800)
        at = now
        guard tokens > 0 else {
            waited = true
            return false
        }
        tokens -= Double(bytes)
        return true
    }
}

/// Decides how much parity items get. It costs a tenth or a fifth more data and
/// saves a round trip for each loss, so a short way or one that loses nothing
/// goes without.
struct ParityPlan {
    static let minRoundTrip: TimeInterval = 0.02
    static let minLoss = 0.002
    static let heavyLoss = 0.01
    private static let window: UInt64 = 100 // datagrams

    /// The share of datagrams lost, quick to rise and slow to fall.
    private(set) var loss = 0.0
    private var highest: UInt64 = 0
    private var received: UInt64 = 0

    mutating func reported(highest: UInt64, received: UInt64) {
        guard highest >= self.highest + Self.window, received >= self.received else { return }
        let sent = Double(highest - self.highest), got = Double(received - self.received)
        // The first window has the time before the path was up in it.
        if self.highest > 0 { loss = max(max(0, sent - got) / sent, loss * 0.97) }
        self.highest = highest
        self.received = received
    }

    /// Parity datagrams for an item of so many pieces.
    func groups(pieces: Int, roundTrip: TimeInterval) -> Int {
        guard loss >= Self.minLoss, roundTrip >= Self.minRoundTrip else { return 0 }
        let size = loss >= Self.heavyLoss ? 5 : 10
        return min(255, (pieces + size - 1) / size)
    }
}

/// The UDP path of one session. Its state belongs to the socket's queue; the
/// methods for the server only hand work to it.
final class MediaSession {
    /// Items are kept this long after they were last sent, to be sent again.
    static let keep: TimeInterval = 1.5
    static let beat: TimeInterval = 0.05
    /// On a link that became slower, more than this in line is not worth sending.
    static let maxWait: TimeInterval = 0.25
    static let lateAfter: TimeInterval = 0.03

    let id: UInt32
    let offer: MediaOffer
    /// The path changed. Called on the socket's queue.
    var onPath: ((Bool) -> Void)?
    /// The client has every picture up to this number, or needs none of them.
    var onVideoDone: ((UInt32) -> Void)?
    /// The way carries only so many kbit/s now; nil when that limit is gone.
    var onLimit: ((Int?) -> Void)?
    /// So many bytes have arrived since the last call. On the socket's queue.
    var onArrived: ((Int) -> Void)?
    /// Pictures that waited too long were discarded: only a keyframe helps now.
    var onShed: (() -> Void)?
    /// Tests: whether to lose a datagram.
    var loses: (() -> Bool)?
    /// The client measures the link. Set before the offer is sent.
    var measuresLink = false
    /// The client understands parity. Set before the offer is sent.
    var takesParity = false

    struct Item {
        let payload: Data
        var at: TimeInterval
        let since: TimeInterval
        var groups = 0
        /// The counter each piece was last sent with, 0 while it waits to be sent.
        var sent: [UInt64] = []
        /// Parity has the longer header.
        var pieceSize: Int { groups > 0 ? MediaWire.maxPlain - MediaWire.parityHeader : MediaWire.maxPiece }
        var count: Int { max(1, (payload.count + pieceSize - 1) / pieceSize) }

        /// Bytes of a piece, or of parity after the last one.
        func size(_ index: Int) -> Int {
            index < count ? max(0, min(pieceSize, payload.count - index * pieceSize)) : min(pieceSize, payload.count)
        }

        func piece(_ index: Int) -> Data {
            let start = payload.startIndex + index * pieceSize
            return payload[start..<min(start + pieceSize, payload.endIndex)]
        }

        func parity(_ group: Int) -> Data {
            var sum = [UInt8](repeating: 0, count: min(pieceSize, payload.count))
            for index in stride(from: group, to: count, by: groups) {
                piece(index).withUnsafeBytes { bytes in
                    for i in 0..<bytes.count { sum[i] ^= bytes[i] }
                }
            }
            return Data(sum)
        }
    }

    /// From `count` of the item on, the index is that of a parity group.
    private struct Piece { let stream: UInt8, number: UInt32, index: Int }

    private let socket: MediaSocket
    private var out: MediaSeal
    private let incoming: MediaSeal
    private var peer: Data?
    private var newest: UInt64 = 0 // counter of the client's newest report
    private var path = MediaPath()
    private var pacer = MediaPacer()
    private var plan = ParityPlan()
    private var items: [[UInt32: Item]] = [[:], [:]]
    private var tips: [UInt32] = [0, 0] // last items handed over
    private var again: [Piece] = []
    private var fresh: [Piece] = []
    private var freshHead = 0
    private var pumpScheduled = false
    private var beatTimer: DispatchSourceTimer?
    private var lastDone: UInt32 = 0
    private var lastReceived: UInt64 = 0
    private var toldLimit: Double?
    private var needsKey = false // since pictures were discarded
    private var firstKept: UInt32 = 0 // the keyframe after them

    fileprivate init(socket: MediaSocket, id: UInt32, keys: (Data, Data)) {
        self.socket = socket
        self.id = id
        offer = MediaOffer(port: socket.port, session: id, hostToClient: keys.0, clientToHost: keys.1)
        out = MediaSeal(key: keys.0, session: id)
        incoming = MediaSeal(key: keys.1, session: id)
    }

    // MARK: For the server

    func setBitrate(kbps: Int) { socket.queue.async { self.pacer.setBitrate(kbps: kbps) } }
    func sendVideo(_ payload: Data, number: UInt32, key: Bool) { send(payload, stream: 0, number: number, key: key) }
    func sendAudio(_ payload: Data, number: UInt32) { send(payload, stream: 1, number: number, key: false) }

    func close() {
        socket.queue.async { [self] in
            onPath = nil
            onVideoDone = nil
            onLimit = nil
            onArrived = nil
            onShed = nil
            beatTimer?.cancel()
            beatTimer = nil
            clear()
            socket.sessions[id] = nil
        }
    }

    // MARK: On the queue

    private func send(_ payload: Data, stream: UInt8, number: UInt32, key: Bool) {
        socket.queue.async { [self] in
            guard path.onUDP else { return } // the server learns it in a moment
            if stream == 0, needsKey {
                guard key else { return }
                needsKey = false
                firstKept = number
            }
            var item = Item(payload: payload, at: SendGate.now(), since: SendGate.now())
            if takesParity, pacer.limit == nil { item.groups = plan.groups(pieces: item.count, roundTrip: path.roundTrip) }
            item.sent = Array(repeating: 0, count: item.count)
            items[Int(stream)][number] = item
            tips[Int(stream)] = number
            let pieces = (0..<(item.count + item.groups)).map { Piece(stream: stream, number: number, index: $0) }
            if stream == 1 {
                again.append(contentsOf: pieces) // sound goes before pictures
            } else {
                fresh.append(contentsOf: pieces)
            }
            pump()
        }
    }

    private func clear() {
        items = [[:], [:]]
        again = []
        fresh = []
        freshHead = 0
        needsKey = false
        firstKept = 0
        pacer.forgetLimit()
        toldLimit = nil // the server forgets it too when the path changes
    }

    /// Tells the server what the way carries, and discards the pictures in line
    /// when they would take too long: a new keyframe gets there sooner. One at a
    /// time, or no keyframe would ever arrive.
    private func followLimit() {
        let limit = pacer.limit
        if (limit == nil) != (toldLimit == nil) || abs((limit ?? 0) - (toldLimit ?? 0)) > (toldLimit ?? 0) * 0.1 {
            toldLimit = limit
            onLimit?(limit.map { Int($0 / 125) })
        }
        guard let limit, pacer.collapsed, !needsKey, lastDone >= firstKept else { return }
        let waiting = fresh.count - freshHead + again.reduce(0) { $0 + ($1.stream == 0 ? 1 : 0) }
        guard Double(waiting * MediaWire.maxDatagram) > limit * Self.maxWait else { return }
        items[0] = [:]
        fresh = []
        freshHead = 0
        again.removeAll { $0.stream == 0 }
        needsKey = true
        onShed?()
    }

    fileprivate func received(_ datagram: Data, from address: Data) {
        guard let (counter, plain) = incoming.open(datagram), counter > newest,
              let report = MediaReport(plain) else { return }
        newest = counter
        peer = address // it moves with the client's network
        let now = SendGate.now()
        startBeat()
        switch path.reported(report, at: now) {
        case .none:
            break
        case .probe(let nonce):
            var w = ByteWriter(capacity: MediaWire.maxPlain)
            w.writeUInt8(MediaWire.probe)
            w.writeUInt64(nonce)
            w.writeData(Data(count: MediaWire.maxPlain - 9))
            transmit(w.data, at: now)
            if measuresLink {
                measuresLink = false
                sendTrain(at: now)
            }
            return
        case .up:
            clear()
            onPath?(true)
            return
        }
        guard path.onUDP else { return }
        if let received = report.received {
            plan.reported(highest: report.highest, received: received)
            if received > lastReceived {
                onArrived?(Int(received - lastReceived) * MediaWire.maxDatagram)
                lastReceived = received
            }
            let overdue = path.roundTrip * 2 + Self.lateAfter
            let late = items[0].values.contains { now - $0.since > overdue }
            pacer.reported(highest: report.highest, received: received, late: late, at: now)
        }
        if report.videoDone > lastDone {
            lastDone = report.videoDone
            onVideoDone?(lastDone)
        }
        for (stream, done) in [report.videoDone, report.audioDone].enumerated() {
            for number in items[stream].keys where number <= done { items[stream][number] = nil }
        }
        for ask in report.asks where ask.stream < 2 {
            guard let item = items[Int(ask.stream)][ask.number] else { continue }
            let first = Int(ask.first)
            let end = ask.count == 0 ? item.count : min(item.count, first + Int(ask.count))
            guard first < end else { continue }
            // The client asks again before the answer to the last request can be
            // there. A piece is lost only when a later datagram has arrived.
            for index in first..<end where item.sent[index] != 0 && item.sent[index] <= report.highest {
                items[Int(ask.stream)][ask.number]?.sent[index] = 0
                again.append(Piece(stream: ask.stream, number: ask.number, index: index))
            }
        }
        followLimit()
        pump()
    }

    private func pump() {
        guard !pumpScheduled else { return }
        let now = SendGate.now()
        var sentAny = false
        while true {
            let resend = !again.isEmpty
            guard resend || freshHead < fresh.count else { break }
            let piece = resend ? again[0] : fresh[freshHead]
            guard let item = items[Int(piece.stream)][piece.number] else {
                drop(resend)
                continue
            }
            // Small pictures fill no datagram; as full ones they would be charged up
            // to twice their size and wait here for nothing. A limit counts datagrams.
            let size = pacer.limit == nil ? item.size(piece.index) + MediaWire.overhead : MediaWire.maxDatagram
            guard pacer.take(size, at: now) else {
                pumpScheduled = true
                socket.queue.asyncAfter(deadline: .now() + .milliseconds(1)) { [weak self] in
                    self?.pumpScheduled = false
                    self?.pump()
                }
                return
            }
            drop(resend)
            items[Int(piece.stream)][piece.number]?.at = now
            var w = ByteWriter(capacity: MediaWire.maxPlain)
            let parity = piece.index >= item.count
            w.writeUInt8(parity ? MediaWire.parity : MediaWire.piece)
            w.writeUInt8(piece.stream)
            w.writeUInt32(piece.number)
            if parity {
                w.writeUInt8(UInt8(piece.index - item.count))
                w.writeUInt8(UInt8(item.groups))
                w.writeUInt16(UInt16(item.count))
                w.writeUInt16(UInt16(item.piece(item.count - 1).count))
                w.writeData(item.parity(piece.index - item.count))
            } else {
                w.writeUInt16(UInt16(piece.index))
                w.writeUInt16(UInt16(item.count))
                w.writeData(item.piece(piece.index))
            }
            transmit(w.data, at: now)
            if !parity { items[Int(piece.stream)][piece.number]?.sent[piece.index] = out.counter }
            sentAny = true
        }
        if sentAny { sendTip(at: now) } // shows a loss at the very end
    }

    private func drop(_ resend: Bool) {
        if resend {
            again.removeFirst()
        } else {
            freshHead += 1
            if freshHead == fresh.count {
                fresh.removeAll(keepingCapacity: true)
                freshHead = 0
            }
        }
    }

    private func sendTip(at now: TimeInterval) {
        var w = ByteWriter(capacity: 9)
        w.writeUInt8(MediaWire.tip)
        w.writeUInt32(tips[0])
        w.writeUInt32(tips[1])
        transmit(w.data, at: now)
    }

    /// Datagrams at once, without the pacer: the way itself spreads them out.
    private func sendTrain(at now: TimeInterval) {
        for index in 0..<MediaWire.trainLength {
            var w = ByteWriter(capacity: MediaWire.maxPlain)
            w.writeUInt8(MediaWire.train)
            w.writeUInt8(index)
            w.writeUInt8(MediaWire.trainLength)
            w.writeData(Data(count: MediaWire.maxPlain - 3))
            transmit(w.data, at: now)
        }
    }

    private func transmit(_ plain: Data, at now: TimeInterval) {
        guard let peer, let datagram = out.seal(plain) else { return }
        if path.onUDP { path.sent(out.counter, at: now) }
        if loses?() == true { return }
        socket.send(datagram, to: peer)
    }

    private func startBeat() {
        guard beatTimer == nil else { return }
        let timer = DispatchSource.makeTimerSource(queue: socket.queue)
        timer.schedule(deadline: .now() + Self.beat, repeating: Self.beat, leeway: .milliseconds(5))
        timer.setEventHandler { [weak self] in self?.onBeat() }
        beatTimer = timer
        timer.resume()
    }

    private func onBeat() {
        let now = SendGate.now()
        if path.failed(at: now) {
            clear()
            onPath?(false)
        }
        guard path.onUDP else { return }
        for stream in 0..<2 {
            for (number, item) in items[stream] where now - item.at > Self.keep {
                // On a slow link a picture can wait long for its turn.
                if stream == 0, freshHead < fresh.count, number >= fresh[freshHead].number { continue }
                items[stream][number] = nil
            }
        }
        if again.isEmpty, freshHead == fresh.count { sendTip(at: now) }
    }
}

/// The host's UDP socket, on the port number of the TCP listener.
final class MediaSocket {
    let port: UInt16
    fileprivate let queue = DispatchQueue(label: "com.myvnc.host.media", qos: .userInteractive)
    fileprivate var sessions: [UInt32: MediaSession] = [:]
    private let fd: Int32
    private let source: DispatchSourceRead

    init?(port: UInt16) {
        let fd = socket(AF_INET6, SOCK_DGRAM, IPPROTO_UDP)
        guard fd >= 0 else { return nil }
        var off: Int32 = 0
        var size: Int32 = 2 << 20
        setsockopt(fd, IPPROTO_IPV6, IPV6_V6ONLY, &off, socklen_t(MemoryLayout<Int32>.size))
        setsockopt(fd, SOL_SOCKET, SO_SNDBUF, &size, socklen_t(MemoryLayout<Int32>.size))
        _ = fcntl(fd, F_SETFL, O_NONBLOCK)
        _ = fcntl(fd, F_SETFD, FD_CLOEXEC)
        var address = sockaddr_in6()
        address.sin6_len = UInt8(MemoryLayout<sockaddr_in6>.size)
        address.sin6_family = sa_family_t(AF_INET6)
        address.sin6_port = port.bigEndian
        address.sin6_addr = in6addr_any
        let bound = withUnsafePointer(to: &address) {
            $0.withMemoryRebound(to: sockaddr.self, capacity: 1) {
                Darwin.bind(fd, $0, socklen_t(MemoryLayout<sockaddr_in6>.size))
            }
        }
        source = DispatchSource.makeReadSource(fileDescriptor: fd, queue: queue)
        self.port = port
        self.fd = fd
        source.setCancelHandler { Darwin.close(fd) }
        source.setEventHandler { [weak self] in self?.read() }
        source.resume()
        if bound != 0 {
            source.cancel()
            return nil
        }
    }

    deinit { source.cancel() }

    func close() {
        source.cancel()
        for session in queue.sync(execute: { Array(sessions.values) }) { session.close() }
    }

    func makeSession() -> MediaSession? {
        var bytes = [UInt8](repeating: 0, count: 64)
        guard SecRandomCopyBytes(kSecRandomDefault, bytes.count, &bytes) == errSecSuccess else { return nil }
        return queue.sync {
            var id = UInt32.random(in: 1...UInt32.max)
            while sessions[id] != nil { id = UInt32.random(in: 1...UInt32.max) }
            let session = MediaSession(socket: self, id: id, keys: (Data(bytes[0..<32]), Data(bytes[32..<64])))
            sessions[id] = session
            return session
        }
    }

    private func read() {
        var buffer = [UInt8](repeating: 0, count: 2048)
        for _ in 0..<64 {
            var address = sockaddr_storage()
            var length = socklen_t(MemoryLayout<sockaddr_storage>.size)
            let n = withUnsafeMutablePointer(to: &address) {
                $0.withMemoryRebound(to: sockaddr.self, capacity: 1) { recvfrom(fd, &buffer, buffer.count, 0, $0, &length) }
            }
            guard n > 0 else { return }
            guard n >= MediaWire.headerSize else { continue }
            let id = buffer[0..<4].reduce(UInt32(0)) { $0 << 8 | UInt32($1) }
            let from = withUnsafeBytes(of: &address) { Data($0.prefix(Int(length))) }
            sessions[id]?.received(Data(buffer[0..<n]), from: from)
        }
    }

    fileprivate func send(_ datagram: Data, to address: Data) {
        // A full buffer loses the datagram, and the client asks for it again.
        datagram.withUnsafeBytes { bytes in
            address.withUnsafeBytes { raw in
                _ = sendto(fd, bytes.baseAddress, bytes.count, 0,
                           raw.baseAddress?.assumingMemoryBound(to: sockaddr.self), socklen_t(raw.count))
            }
        }
    }
}
