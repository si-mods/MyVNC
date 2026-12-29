// SPDX-License-Identifier: GPL-2.0-or-later

import CryptoKit
import Foundation

// MARK: - Protocol Constants

public enum WireConstants {
    public static let magic: [UInt8] = [0x4D, 0x59, 0x43, 0x31] // "MYC1"
    public static let headerSize = 12
    public static let maxPayloadSize: UInt32 = 16 * 1024 * 1024
    public static let maxClipboardSize: Int = 4 * 1024 * 1024
    public static let maxCursorSize = 256
    public static let defaultPort: UInt16 = 5910
    public static let protocolVersion: UInt16 = 1
    public static let serviceType = "_myvnc-host._tcp"
    public static let nonceSize = 32
    public static let proofSize = 32
}

// MARK: - Errors

public enum WireError: Error, Equatable, Sendable {
    case badMagic
    case payloadTooLarge(UInt32)
    case truncated(expected: Int, actual: Int)
    case trailingBytes(Int)
    case invalidUTF8
    case stringTooLong(Int)
    case invalidNonceLength(Int)
    case invalidProofLength(Int)
    case tooManyContacts(Int)
    case unknownMessageType(UInt8)
    case invalidEnumValue(field: String, value: UInt8)
    case invalidCursorShape
}

// MARK: - Capabilities

public struct Caps: OptionSet, Equatable, Sendable {
    public let rawValue: UInt32

    public init(rawValue: UInt32) {
        self.rawValue = rawValue
    }

    public static let h264           = Caps(rawValue: 1 << 0)
    public static let hevc           = Caps(rawValue: 1 << 1)
    public static let chroma444      = Caps(rawValue: 1 << 2)
    public static let fps120         = Caps(rawValue: 1 << 3)
    public static let virtualDisplay = Caps(rawValue: 1 << 4)
    public static let audioPCM       = Caps(rawValue: 1 << 5)
    public static let windowGather   = Caps(rawValue: 1 << 6)
    public static let coreHIDTouch   = Caps(rawValue: 1 << 7)
    public static let clipboard       = Caps(rawValue: 1 << 8)
    public static let screenLocked    = Caps(rawValue: 1 << 9)
    public static let curtain         = Caps(rawValue: 1 << 10)
    public static let sessionTakeover = Caps(rawValue: 1 << 11)
    public static let directUnlock    = Caps(rawValue: 1 << 12)
    public static let ardConflict     = Caps(rawValue: 1 << 13)
    public static let cursorShape     = Caps(rawValue: 1 << 14)
    /// The viewer decodes HEVC 4:4:4 on its GPU. `chroma444` does not say so:
    /// viewers up to 0.10.6 always set it.
    public static let hevc444         = Caps(rawValue: 1 << 15)
    /// Pictures and sound can travel over encrypted UDP, see MediaPath.swift.
    public static let udpMedia        = Caps(rawValue: 1 << 16)
    /// The viewer measures the link from a train of datagrams.
    public static let linkProbe       = Caps(rawValue: 1 << 17)
    /// The viewer decodes `AudioFormat.aac`.
    public static let audioAAC        = Caps(rawValue: 1 << 18)
    /// The viewer repairs losses from parity datagrams.
    public static let parity          = Caps(rawValue: 1 << 19)
}

// MARK: - Message Types

public enum MessageType: UInt8, Sendable {
    case hello            = 0x01
    case welcome          = 0x02
    case auth             = 0x03
    case authResult       = 0x04

    case videoFrame       = 0x10
    case audioFrame       = 0x11
    case sessionTakenOver = 0x14

    case configureDisplay = 0x20
    case displayChanged   = 0x21
    case gatherWindows    = 0x22
    case gatherResult     = 0x23
    case cursorShape      = 0x24

    case pointerEvent     = 0x30
    case scrollEvent      = 0x31
    case keyEvent         = 0x32
    case touchEvent       = 0x33
    case clipboard        = 0x34

    case requestKeyframe  = 0x40
    case feedback         = 0x41

    case ping             = 0x50
    case pong             = 0x51

    case mediaOffer       = 0x60
    case mediaSwitch      = 0x61
}

// MARK: - Supporting Enums

public enum VideoCodec: UInt8, Sendable, Equatable {
    case h264 = 1
    case hevc = 2
}

public enum VideoChroma: UInt8, Sendable, Equatable {
    case yuv420 = 0
    case yuv444 = 1
}

public enum AudioFormat: UInt8, Sendable, Equatable {
    case pcm16LE = 1
    case aac = 2 // one AAC-LC access unit, without a header
}

public enum GatherStatus: UInt8, Sendable, Equatable {
    case ok               = 0
    case noAXPermission   = 1
    case noVirtualDisplay = 2
}

public enum PointerKind: UInt8, Sendable, Equatable {
    case move = 0
    case down = 1
    case up   = 2
}

public enum TouchPhase: UInt8, Sendable, Equatable {
    case began      = 0
    case moved      = 1
    case stationary = 2
    case ended      = 3
    case cancelled  = 4
}

// MARK: - Wire Frame

public struct Frame: Equatable, Sendable {
    public let type: UInt8
    public let flags: UInt8
    public let payload: Data

    public init(type: UInt8, flags: UInt8 = 0, payload: Data = Data()) {
        self.type = type
        self.flags = flags
        self.payload = payload
    }

    public init(type: MessageType, flags: UInt8 = 0, payload: Data = Data()) {
        self.type = type.rawValue
        self.flags = flags
        self.payload = payload
    }

    public func encode() throws -> Data {
        guard UInt64(payload.count) <= UInt64(WireConstants.maxPayloadSize) else {
            throw WireError.payloadTooLarge(UInt32(min(UInt64(payload.count), UInt64(UInt32.max))))
        }
        var writer = ByteWriter(capacity: WireConstants.headerSize + payload.count)
        writer.writeBytes(WireConstants.magic)
        writer.writeUInt8(type)
        writer.writeUInt8(flags)
        writer.writeUInt16(0) // Reserved
        writer.writeUInt32(UInt32(payload.count))
        writer.writeData(payload)
        return writer.data
    }

    public static func encode(type: MessageType, flags: UInt8 = 0, payload: Data = Data()) throws -> Data {
        try Frame(type: type, flags: flags, payload: payload).encode()
    }
}

// MARK: - Incremental Frame Stream Buffer

public final class FrameBuffer {
    private var bytes: [UInt8] = []
    private var readOffset = 0
    private let maxPayloadSize: UInt32

    public init(maxPayloadSize: UInt32 = WireConstants.maxPayloadSize) {
        self.maxPayloadSize = maxPayloadSize
    }

    public var bufferedByteCount: Int {
        bytes.count - readOffset
    }

    public func append(_ data: Data) {
        guard !data.isEmpty else { return }
        bytes.append(contentsOf: data)
    }

    public func append(_ chunk: [UInt8]) {
        guard !chunk.isEmpty else { return }
        bytes.append(contentsOf: chunk)
    }

    public func nextFrame() throws -> Frame? {
        let available = bytes.count - readOffset
        guard available >= WireConstants.headerSize else {
            return nil
        }

        let m0 = bytes[readOffset]
        let m1 = bytes[readOffset + 1]
        let m2 = bytes[readOffset + 2]
        let m3 = bytes[readOffset + 3]
        guard m0 == WireConstants.magic[0],
              m1 == WireConstants.magic[1],
              m2 == WireConstants.magic[2],
              m3 == WireConstants.magic[3] else {
            throw WireError.badMagic
        }

        let type = bytes[readOffset + 4]
        let flags = bytes[readOffset + 5]
        // [6..7] reserved uint16 ignored on read
        let length = (UInt32(bytes[readOffset + 8]) << 24)
            | (UInt32(bytes[readOffset + 9]) << 16)
            | (UInt32(bytes[readOffset + 10]) << 8)
            | UInt32(bytes[readOffset + 11])

        guard length <= maxPayloadSize else {
            throw WireError.payloadTooLarge(length)
        }

        let totalSize = WireConstants.headerSize + Int(length)
        guard available >= totalSize else {
            return nil
        }

        let payloadStart = readOffset + WireConstants.headerSize
        let payloadEnd = payloadStart + Int(length)
        let payload = length == 0 ? Data() : Data(bytes[payloadStart..<payloadEnd])

        readOffset = payloadEnd
        compactIfNeeded()

        return Frame(type: type, flags: flags, payload: payload)
    }

    public func reset() {
        bytes.removeAll(keepingCapacity: false)
        readOffset = 0
    }

    private func compactIfNeeded() {
        if readOffset == bytes.count {
            bytes.removeAll(keepingCapacity: bytes.capacity <= 256 * 1024)
            readOffset = 0
        } else if readOffset >= 64 * 1024 && readOffset * 2 >= bytes.count {
            bytes.removeFirst(readOffset)
            readOffset = 0
        }
    }
}

// MARK: - Big-Endian ByteWriter / ByteReader

public struct ByteWriter {
    private var bytes: [UInt8]

    public init(capacity: Int = 64) {
        self.bytes = []
        self.bytes.reserveCapacity(capacity)
    }

    public var data: Data {
        Data(bytes)
    }

    public mutating func writeUInt8(_ value: UInt8) {
        bytes.append(value)
    }

    public mutating func writeUInt16(_ value: UInt16) {
        bytes.append(UInt8((value >> 8) & 0xFF))
        bytes.append(UInt8(value & 0xFF))
    }

    public mutating func writeUInt32(_ value: UInt32) {
        bytes.append(UInt8((value >> 24) & 0xFF))
        bytes.append(UInt8((value >> 16) & 0xFF))
        bytes.append(UInt8((value >> 8) & 0xFF))
        bytes.append(UInt8(value & 0xFF))
    }

    public mutating func writeUInt64(_ value: UInt64) {
        bytes.append(UInt8((value >> 56) & 0xFF))
        bytes.append(UInt8((value >> 48) & 0xFF))
        bytes.append(UInt8((value >> 40) & 0xFF))
        bytes.append(UInt8((value >> 32) & 0xFF))
        bytes.append(UInt8((value >> 24) & 0xFF))
        bytes.append(UInt8((value >> 16) & 0xFF))
        bytes.append(UInt8((value >> 8) & 0xFF))
        bytes.append(UInt8(value & 0xFF))
    }

    public mutating func writeFloat32(_ value: Float) {
        writeUInt32(value.bitPattern)
    }

    public mutating func writeBytes(_ slice: [UInt8]) {
        bytes.append(contentsOf: slice)
    }

    public mutating func writeData(_ data: Data) {
        guard !data.isEmpty else { return }
        bytes.append(contentsOf: data)
    }

    public mutating func writeString16(_ string: String) throws {
        let utf8 = Array(string.utf8)
        guard utf8.count <= Int(UInt16.max) else {
            throw WireError.stringTooLong(utf8.count)
        }
        writeUInt16(UInt16(utf8.count))
        bytes.append(contentsOf: utf8)
    }

    public mutating func writeZeros(_ count: Int) {
        guard count > 0 else { return }
        bytes.append(contentsOf: repeatElement(0, count: count))
    }
}

public struct ByteReader {
    private let bytes: [UInt8]
    private var offset = 0

    public init(_ data: Data) {
        self.bytes = Array(data)
    }

    public var remaining: Int {
        bytes.count - offset
    }

    public mutating func readUInt8() throws -> UInt8 {
        try require(1)
        let value = bytes[offset]
        offset += 1
        return value
    }

    public mutating func readUInt16() throws -> UInt16 {
        try require(2)
        let value = (UInt16(bytes[offset]) << 8) | UInt16(bytes[offset + 1])
        offset += 2
        return value
    }

    public mutating func readUInt32() throws -> UInt32 {
        try require(4)
        let value = (UInt32(bytes[offset]) << 24)
            | (UInt32(bytes[offset + 1]) << 16)
            | (UInt32(bytes[offset + 2]) << 8)
            | UInt32(bytes[offset + 3])
        offset += 4
        return value
    }

    public mutating func readUInt64() throws -> UInt64 {
        try require(8)
        let high = UInt64(try readUInt32())
        let low = UInt64(try readUInt32())
        return (high << 32) | low
    }

    public mutating func readFloat32() throws -> Float {
        Float(bitPattern: try readUInt32())
    }

    public mutating func readData(count: Int) throws -> Data {
        try require(count)
        if count == 0 {
            return Data()
        }
        let slice = Data(bytes[offset..<(offset + count)])
        offset += count
        return slice
    }

    public mutating func readRemainingData() -> Data {
        guard offset < bytes.count else { return Data() }
        let slice = Data(bytes[offset..<bytes.count])
        offset = bytes.count
        return slice
    }

    public mutating func readString16() throws -> String {
        let len = Int(try readUInt16())
        let raw = try readData(count: len)
        guard let str = String(data: raw, encoding: .utf8) else {
            throw WireError.invalidUTF8
        }
        return str
    }

    public mutating func skip(_ count: Int) throws {
        try require(count)
        offset += count
    }

    public func ensureEmpty() throws {
        if remaining != 0 {
            throw WireError.trailingBytes(remaining)
        }
    }

    private func require(_ count: Int) throws {
        guard remaining >= count else {
            throw WireError.truncated(expected: count, actual: remaining)
        }
    }
}

// MARK: - Auth Crypto Helpers

public func computeClientProof(token: String, serverNonce: Data, clientNonce: Data) throws -> Data {
    guard serverNonce.count == WireConstants.nonceSize else {
        throw WireError.invalidNonceLength(serverNonce.count)
    }
    guard clientNonce.count == WireConstants.nonceSize else {
        throw WireError.invalidNonceLength(clientNonce.count)
    }
    let key = SymmetricKey(data: Data(token.utf8))
    var msg = Data("myvnc-companion-v1:".utf8)
    msg.append(serverNonce)
    msg.append(clientNonce)
    let mac = HMAC<SHA256>.authenticationCode(for: msg, using: key)
    return Data(mac)
}

public func computeServerProof(token: String, serverNonce: Data, clientNonce: Data) throws -> Data {
    guard serverNonce.count == WireConstants.nonceSize else {
        throw WireError.invalidNonceLength(serverNonce.count)
    }
    guard clientNonce.count == WireConstants.nonceSize else {
        throw WireError.invalidNonceLength(clientNonce.count)
    }
    let key = SymmetricKey(data: Data(token.utf8))
    var msg = Data("myvnc-server-v1:".utf8)
    msg.append(clientNonce)
    msg.append(serverNonce)
    let mac = HMAC<SHA256>.authenticationCode(for: msg, using: key)
    return Data(mac)
}

public func constantTimeEqual(_ lhs: Data, _ rhs: Data) -> Bool {
    guard lhs.count == rhs.count else { return false }
    let a = Array(lhs)
    let b = Array(rhs)
    var diff: UInt8 = 0
    for i in 0..<a.count {
        diff |= a[i] ^ b[i]
    }
    return diff == 0
}

// MARK: - Wire Messages

public protocol WireMessage: Equatable, Sendable {
    static var messageType: MessageType { get }
    func encodePayload() throws -> Data
    static func decodePayload(_ data: Data) throws -> Self
}

public extension WireMessage {
    func encodeFrame(flags: UInt8 = 0) throws -> Data {
        try Frame.encode(type: Self.messageType, flags: flags, payload: encodePayload())
    }
}

public struct Hello: WireMessage {
    public static let messageType: MessageType = .hello

    public var version: UInt16
    public var caps: Caps
    public var logicalW: UInt16
    public var logicalH: UInt16
    public var scaleMilli: UInt16
    public var maxFPS: UInt16
    public var clientName: String

    public init(
        version: UInt16 = WireConstants.protocolVersion,
        caps: Caps,
        logicalW: UInt16,
        logicalH: UInt16,
        scaleMilli: UInt16,
        maxFPS: UInt16,
        clientName: String
    ) {
        self.version = version
        self.caps = caps
        self.logicalW = logicalW
        self.logicalH = logicalH
        self.scaleMilli = scaleMilli
        self.maxFPS = maxFPS
        self.clientName = clientName
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 16 + clientName.utf8.count)
        w.writeUInt16(version)
        w.writeUInt32(caps.rawValue)
        w.writeUInt16(logicalW)
        w.writeUInt16(logicalH)
        w.writeUInt16(scaleMilli)
        w.writeUInt16(maxFPS)
        try w.writeString16(clientName)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> Hello {
        var r = ByteReader(data)
        let version = try r.readUInt16()
        let caps = Caps(rawValue: try r.readUInt32())
        let logicalW = try r.readUInt16()
        let logicalH = try r.readUInt16()
        let scaleMilli = try r.readUInt16()
        let maxFPS = try r.readUInt16()
        let clientName = try r.readString16()
        try r.ensureEmpty()
        return Hello(
            version: version,
            caps: caps,
            logicalW: logicalW,
            logicalH: logicalH,
            scaleMilli: scaleMilli,
            maxFPS: maxFPS,
            clientName: clientName
        )
    }
}

public struct Welcome: WireMessage {
    public static let messageType: MessageType = .welcome

    public var version: UInt16
    public var caps: Caps
    public var pixelW: UInt16
    public var pixelH: UInt16
    public var scaleMilli: UInt16
    public var refreshHz: UInt16
    public var serverNonce: Data
    public var hostName: String
    public var osVersion: String

    public init(
        version: UInt16 = WireConstants.protocolVersion,
        caps: Caps,
        pixelW: UInt16,
        pixelH: UInt16,
        scaleMilli: UInt16,
        refreshHz: UInt16,
        serverNonce: Data,
        hostName: String,
        osVersion: String
    ) {
        self.version = version
        self.caps = caps
        self.pixelW = pixelW
        self.pixelH = pixelH
        self.scaleMilli = scaleMilli
        self.refreshHz = refreshHz
        self.serverNonce = serverNonce
        self.hostName = hostName
        self.osVersion = osVersion
    }

    public func encodePayload() throws -> Data {
        guard serverNonce.count == WireConstants.nonceSize else {
            throw WireError.invalidNonceLength(serverNonce.count)
        }
        var w = ByteWriter(capacity: 50 + hostName.utf8.count + osVersion.utf8.count)
        w.writeUInt16(version)
        w.writeUInt32(caps.rawValue)
        w.writeUInt16(pixelW)
        w.writeUInt16(pixelH)
        w.writeUInt16(scaleMilli)
        w.writeUInt16(refreshHz)
        w.writeData(serverNonce)
        try w.writeString16(hostName)
        try w.writeString16(osVersion)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> Welcome {
        var r = ByteReader(data)
        let version = try r.readUInt16()
        let caps = Caps(rawValue: try r.readUInt32())
        let pixelW = try r.readUInt16()
        let pixelH = try r.readUInt16()
        let scaleMilli = try r.readUInt16()
        let refreshHz = try r.readUInt16()
        let serverNonce = try r.readData(count: WireConstants.nonceSize)
        let hostName = try r.readString16()
        let osVersion = try r.readString16()
        try r.ensureEmpty()
        return Welcome(
            version: version,
            caps: caps,
            pixelW: pixelW,
            pixelH: pixelH,
            scaleMilli: scaleMilli,
            refreshHz: refreshHz,
            serverNonce: serverNonce,
            hostName: hostName,
            osVersion: osVersion
        )
    }
}

public struct Auth: WireMessage {
    public static let messageType: MessageType = .auth

    public var clientNonce: Data
    public var clientProof: Data

    public init(clientNonce: Data, clientProof: Data) {
        self.clientNonce = clientNonce
        self.clientProof = clientProof
    }

    public func encodePayload() throws -> Data {
        guard clientNonce.count == WireConstants.nonceSize else {
            throw WireError.invalidNonceLength(clientNonce.count)
        }
        guard clientProof.count == WireConstants.proofSize else {
            throw WireError.invalidProofLength(clientProof.count)
        }
        var w = ByteWriter(capacity: 64)
        w.writeData(clientNonce)
        w.writeData(clientProof)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> Auth {
        var r = ByteReader(data)
        let clientNonce = try r.readData(count: WireConstants.nonceSize)
        let clientProof = try r.readData(count: WireConstants.proofSize)
        try r.ensureEmpty()
        return Auth(clientNonce: clientNonce, clientProof: clientProof)
    }
}

public struct AuthResult: WireMessage {
    public static let messageType: MessageType = .authResult

    public var ok: Bool
    public var serverProof: Data
    public var reason: String

    public init(ok: Bool, serverProof: Data, reason: String = "") {
        self.ok = ok
        self.serverProof = serverProof
        self.reason = reason
    }

    public func encodePayload() throws -> Data {
        guard serverProof.count == WireConstants.proofSize else {
            throw WireError.invalidProofLength(serverProof.count)
        }
        var w = ByteWriter(capacity: 36 + reason.utf8.count)
        w.writeUInt8(ok ? 1 : 0)
        w.writeUInt8(0) // Reserved
        w.writeData(serverProof)
        try w.writeString16(reason)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> AuthResult {
        var r = ByteReader(data)
        let okByte = try r.readUInt8()
        _ = try r.readUInt8() // Reserved
        let serverProof = try r.readData(count: WireConstants.proofSize)
        let reason = try r.readString16()
        try r.ensureEmpty()
        return AuthResult(ok: okByte != 0, serverProof: serverProof, reason: reason)
    }
}

public struct VideoFrame: WireMessage {
    public static let messageType: MessageType = .videoFrame
    public static let flagKeyframe: UInt8 = 1 << 0

    public var ptsUs: UInt64
    public var codec: VideoCodec
    public var chroma: VideoChroma
    public var videoFlags: UInt8
    public var width: UInt16
    public var height: UInt16
    public var bitstream: Data

    public var isKeyframe: Bool {
        (videoFlags & Self.flagKeyframe) != 0
    }

    public init(
        ptsUs: UInt64,
        codec: VideoCodec,
        chroma: VideoChroma,
        videoFlags: UInt8,
        width: UInt16,
        height: UInt16,
        bitstream: Data
    ) {
        self.ptsUs = ptsUs
        self.codec = codec
        self.chroma = chroma
        self.videoFlags = videoFlags
        self.width = width
        self.height = height
        self.bitstream = bitstream
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 16 + bitstream.count)
        w.writeUInt64(ptsUs)
        w.writeUInt8(codec.rawValue)
        w.writeUInt8(chroma.rawValue)
        w.writeUInt8(videoFlags)
        w.writeUInt8(0) // Reserved
        w.writeUInt16(width)
        w.writeUInt16(height)
        w.writeData(bitstream)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> VideoFrame {
        var r = ByteReader(data)
        let ptsUs = try r.readUInt64()
        let codecRaw = try r.readUInt8()
        guard let codec = VideoCodec(rawValue: codecRaw) else {
            throw WireError.invalidEnumValue(field: "VideoCodec", value: codecRaw)
        }
        let chromaRaw = try r.readUInt8()
        guard let chroma = VideoChroma(rawValue: chromaRaw) else {
            throw WireError.invalidEnumValue(field: "VideoChroma", value: chromaRaw)
        }
        let videoFlags = try r.readUInt8()
        _ = try r.readUInt8() // Reserved
        let width = try r.readUInt16()
        let height = try r.readUInt16()
        let bitstream = r.readRemainingData()
        return VideoFrame(
            ptsUs: ptsUs,
            codec: codec,
            chroma: chroma,
            videoFlags: videoFlags,
            width: width,
            height: height,
            bitstream: bitstream
        )
    }
}

public struct AudioFrame: WireMessage {
    public static let messageType: MessageType = .audioFrame

    public var ptsUs: UInt64
    public var sampleRate: UInt32
    public var channels: UInt8
    public var format: AudioFormat
    public var pcm: Data

    public init(
        ptsUs: UInt64,
        sampleRate: UInt32,
        channels: UInt8,
        format: AudioFormat = .pcm16LE,
        pcm: Data
    ) {
        self.ptsUs = ptsUs
        self.sampleRate = sampleRate
        self.channels = channels
        self.format = format
        self.pcm = pcm
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 16 + pcm.count)
        w.writeUInt64(ptsUs)
        w.writeUInt32(sampleRate)
        w.writeUInt8(channels)
        w.writeUInt8(format.rawValue)
        w.writeUInt16(0) // Reserved
        w.writeData(pcm)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> AudioFrame {
        var r = ByteReader(data)
        let ptsUs = try r.readUInt64()
        let sampleRate = try r.readUInt32()
        let channels = try r.readUInt8()
        let formatRaw = try r.readUInt8()
        guard let format = AudioFormat(rawValue: formatRaw) else {
            throw WireError.invalidEnumValue(field: "AudioFormat", value: formatRaw)
        }
        _ = try r.readUInt16() // Reserved
        let pcm = r.readRemainingData()
        return AudioFrame(ptsUs: ptsUs, sampleRate: sampleRate, channels: channels, format: format, pcm: pcm)
    }
}

public struct ConfigureDisplay: WireMessage {
    public static let messageType: MessageType = .configureDisplay

    public var logicalW: UInt16
    public var logicalH: UInt16
    public var scaleMilli: UInt16
    public var refreshHz: UInt16
    public var flags: UInt16

    public init(logicalW: UInt16, logicalH: UInt16, scaleMilli: UInt16, refreshHz: UInt16, flags: UInt16 = 0) {
        self.logicalW = logicalW
        self.logicalH = logicalH
        self.scaleMilli = scaleMilli
        self.refreshHz = refreshHz
        self.flags = flags
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 10)
        w.writeUInt16(logicalW)
        w.writeUInt16(logicalH)
        w.writeUInt16(scaleMilli)
        w.writeUInt16(refreshHz)
        w.writeUInt16(flags)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> ConfigureDisplay {
        var r = ByteReader(data)
        let logicalW = try r.readUInt16()
        let logicalH = try r.readUInt16()
        let scaleMilli = try r.readUInt16()
        let refreshHz = try r.readUInt16()
        let flags = try r.readUInt16()
        try r.ensureEmpty()
        return ConfigureDisplay(logicalW: logicalW, logicalH: logicalH, scaleMilli: scaleMilli, refreshHz: refreshHz, flags: flags)
    }
}

public struct DisplayChanged: WireMessage {
    public static let messageType: MessageType = .displayChanged

    public var pixelW: UInt16
    public var pixelH: UInt16
    public var scaleMilli: UInt16
    public var refreshHz: UInt16
    public var virtual: Bool

    public init(pixelW: UInt16, pixelH: UInt16, scaleMilli: UInt16, refreshHz: UInt16, virtual: Bool) {
        self.pixelW = pixelW
        self.pixelH = pixelH
        self.scaleMilli = scaleMilli
        self.refreshHz = refreshHz
        self.virtual = virtual
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 10)
        w.writeUInt16(pixelW)
        w.writeUInt16(pixelH)
        w.writeUInt16(scaleMilli)
        w.writeUInt16(refreshHz)
        w.writeUInt8(virtual ? 1 : 0)
        w.writeUInt8(0) // Reserved
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> DisplayChanged {
        var r = ByteReader(data)
        let pixelW = try r.readUInt16()
        let pixelH = try r.readUInt16()
        let scaleMilli = try r.readUInt16()
        let refreshHz = try r.readUInt16()
        let virtualByte = try r.readUInt8()
        _ = try r.readUInt8() // Reserved
        try r.ensureEmpty()
        return DisplayChanged(pixelW: pixelW, pixelH: pixelH, scaleMilli: scaleMilli, refreshHz: refreshHz, virtual: virtualByte != 0)
    }
}

public struct GatherWindows: WireMessage {
    public static let messageType: MessageType = .gatherWindows

    public var restore: Bool

    public init(restore: Bool) {
        self.restore = restore
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 2)
        w.writeUInt8(restore ? 1 : 0)
        w.writeUInt8(0) // Reserved
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> GatherWindows {
        var r = ByteReader(data)
        let restoreByte = try r.readUInt8()
        _ = try r.readUInt8() // Reserved
        try r.ensureEmpty()
        return GatherWindows(restore: restoreByte != 0)
    }
}

public struct GatherResult: WireMessage {
    public static let messageType: MessageType = .gatherResult

    public var moved: UInt16
    public var restored: UInt16
    public var status: GatherStatus

    public init(moved: UInt16, restored: UInt16, status: GatherStatus) {
        self.moved = moved
        self.restored = restored
        self.status = status
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 6)
        w.writeUInt16(moved)
        w.writeUInt16(restored)
        w.writeUInt8(status.rawValue)
        w.writeUInt8(0) // Reserved
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> GatherResult {
        var r = ByteReader(data)
        let moved = try r.readUInt16()
        let restored = try r.readUInt16()
        let statusRaw = try r.readUInt8()
        guard let status = GatherStatus(rawValue: statusRaw) else {
            throw WireError.invalidEnumValue(field: "GatherStatus", value: statusRaw)
        }
        _ = try r.readUInt8() // Reserved
        try r.ensureEmpty()
        return GatherResult(moved: moved, restored: restored, status: status)
    }
}

public struct PointerEvent: WireMessage {
    public static let messageType: MessageType = .pointerEvent

    public var x: Float
    public var y: Float
    public var buttons: UInt8
    public var kind: PointerKind

    public init(x: Float, y: Float, buttons: UInt8, kind: PointerKind) {
        self.x = x
        self.y = y
        self.buttons = buttons
        self.kind = kind
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 12)
        w.writeFloat32(x)
        w.writeFloat32(y)
        w.writeUInt8(buttons)
        w.writeUInt8(kind.rawValue)
        w.writeUInt16(0) // Reserved
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> PointerEvent {
        var r = ByteReader(data)
        let x = try r.readFloat32()
        let y = try r.readFloat32()
        let buttons = try r.readUInt8()
        let kindRaw = try r.readUInt8()
        guard let kind = PointerKind(rawValue: kindRaw) else {
            throw WireError.invalidEnumValue(field: "PointerKind", value: kindRaw)
        }
        _ = try r.readUInt16() // Reserved
        try r.ensureEmpty()
        return PointerEvent(x: x, y: y, buttons: buttons, kind: kind)
    }
}

public struct ScrollEvent: WireMessage {
    public static let messageType: MessageType = .scrollEvent

    public var dx: Float
    public var dy: Float
    public var phase: UInt8

    public init(dx: Float, dy: Float, phase: UInt8 = 0) {
        self.dx = dx
        self.dy = dy
        self.phase = phase
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 12)
        w.writeFloat32(dx)
        w.writeFloat32(dy)
        w.writeUInt8(phase)
        w.writeZeros(3) // Reserved
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> ScrollEvent {
        var r = ByteReader(data)
        let dx = try r.readFloat32()
        let dy = try r.readFloat32()
        let phase = try r.readUInt8()
        try r.skip(3) // Reserved
        try r.ensureEmpty()
        return ScrollEvent(dx: dx, dy: dy, phase: phase)
    }
}

public struct KeyEvent: WireMessage {
    public static let messageType: MessageType = .keyEvent

    public var keySym: UInt32
    public var scanCode: UInt32
    public var down: Bool
    public var mods: UInt8

    public init(keySym: UInt32, scanCode: UInt32, down: Bool, mods: UInt8 = 0) {
        self.keySym = keySym
        self.scanCode = scanCode
        self.down = down
        self.mods = mods
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 12)
        w.writeUInt32(keySym)
        w.writeUInt32(scanCode)
        w.writeUInt8(down ? 1 : 0)
        w.writeUInt8(mods)
        w.writeUInt16(0) // Reserved
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> KeyEvent {
        var r = ByteReader(data)
        let keySym = try r.readUInt32()
        let scanCode = try r.readUInt32()
        let downByte = try r.readUInt8()
        let mods = try r.readUInt8()
        _ = try r.readUInt16() // Reserved
        try r.ensureEmpty()
        return KeyEvent(keySym: keySym, scanCode: scanCode, down: downByte != 0, mods: mods)
    }
}

public struct TouchContact: Equatable, Sendable {
    public var contactID: UInt16
    public var phase: TouchPhase
    public var x: Float
    public var y: Float
    public var pressure: Float

    public init(contactID: UInt16, phase: TouchPhase, x: Float, y: Float, pressure: Float = 1.0) {
        self.contactID = contactID
        self.phase = phase
        self.x = x
        self.y = y
        self.pressure = pressure
    }
}

public struct TouchEvent: WireMessage {
    public static let messageType: MessageType = .touchEvent

    public var contacts: [TouchContact]

    public init(contacts: [TouchContact]) {
        self.contacts = contacts
    }

    public func encodePayload() throws -> Data {
        guard contacts.count <= Int(UInt8.max) else {
            throw WireError.tooManyContacts(contacts.count)
        }
        var w = ByteWriter(capacity: 4 + contacts.count * 16)
        w.writeUInt8(UInt8(contacts.count))
        w.writeZeros(3) // Reserved
        for c in contacts {
            w.writeUInt16(c.contactID)
            w.writeUInt8(c.phase.rawValue)
            w.writeUInt8(0) // Reserved
            w.writeFloat32(c.x)
            w.writeFloat32(c.y)
            w.writeFloat32(c.pressure)
        }
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> TouchEvent {
        var r = ByteReader(data)
        let count = Int(try r.readUInt8())
        try r.skip(3) // Reserved
        var contacts: [TouchContact] = []
        contacts.reserveCapacity(count)
        for _ in 0..<count {
            let contactID = try r.readUInt16()
            let phaseRaw = try r.readUInt8()
            guard let phase = TouchPhase(rawValue: phaseRaw) else {
                throw WireError.invalidEnumValue(field: "TouchPhase", value: phaseRaw)
            }
            _ = try r.readUInt8() // Reserved
            let x = try r.readFloat32()
            let y = try r.readFloat32()
            let pressure = try r.readFloat32()
            contacts.append(TouchContact(contactID: contactID, phase: phase, x: x, y: y, pressure: pressure))
        }
        try r.ensureEmpty()
        return TouchEvent(contacts: contacts)
    }
}

public struct Clipboard: WireMessage {
    public static let messageType: MessageType = .clipboard

    public var text: String

    public init(text: String) {
        self.text = text
    }

    public func encodePayload() throws -> Data {
        let byteCount = text.utf8.count
        guard byteCount <= WireConstants.maxClipboardSize else {
            throw WireError.payloadTooLarge(UInt32(min(UInt64(byteCount), UInt64(UInt32.max))))
        }
        return Data(text.utf8)
    }

    public static func decodePayload(_ data: Data) throws -> Clipboard {
        guard data.count <= WireConstants.maxClipboardSize else {
            throw WireError.payloadTooLarge(UInt32(min(UInt64(data.count), UInt64(UInt32.max))))
        }
        guard let text = String(data: data, encoding: .utf8) else {
            throw WireError.invalidUTF8
        }
        return Clipboard(text: text)
    }
}

public struct RequestKeyframe: WireMessage {
    public static let messageType: MessageType = .requestKeyframe

    public init() {}

    public func encodePayload() throws -> Data {
        Data()
    }

    public static func decodePayload(_ data: Data) throws -> RequestKeyframe {
        var r = ByteReader(data)
        try r.ensureEmpty()
        return RequestKeyframe()
    }
}

public struct Feedback: WireMessage {
    public static let messageType: MessageType = .feedback

    public var rttMs: UInt16
    public var targetBitrateKbps: UInt32
    public var maxFPS: UInt16
    public var queueDepth: UInt16
    public var lossPermille: UInt16

    public init(rttMs: UInt16, targetBitrateKbps: UInt32, maxFPS: UInt16, queueDepth: UInt16, lossPermille: UInt16) {
        self.rttMs = rttMs
        self.targetBitrateKbps = targetBitrateKbps
        self.maxFPS = maxFPS
        self.queueDepth = queueDepth
        self.lossPermille = lossPermille
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 12)
        w.writeUInt16(rttMs)
        w.writeUInt32(targetBitrateKbps)
        w.writeUInt16(maxFPS)
        w.writeUInt16(queueDepth)
        w.writeUInt16(lossPermille)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> Feedback {
        var r = ByteReader(data)
        let rttMs = try r.readUInt16()
        let targetBitrateKbps = try r.readUInt32()
        let maxFPS = try r.readUInt16()
        let queueDepth = try r.readUInt16()
        let lossPermille = try r.readUInt16()
        try r.ensureEmpty()
        return Feedback(
            rttMs: rttMs,
            targetBitrateKbps: targetBitrateKbps,
            maxFPS: maxFPS,
            queueDepth: queueDepth,
            lossPermille: lossPermille
        )
    }
}

public struct Ping: WireMessage {
    public static let messageType: MessageType = .ping

    public var timestampNs: UInt64

    public init(timestampNs: UInt64) {
        self.timestampNs = timestampNs
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 8)
        w.writeUInt64(timestampNs)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> Ping {
        var r = ByteReader(data)
        let ts = try r.readUInt64()
        try r.ensureEmpty()
        return Ping(timestampNs: ts)
    }
}

public struct Pong: WireMessage {
    public static let messageType: MessageType = .pong

    public var timestampNs: UInt64

    public init(timestampNs: UInt64) {
        self.timestampNs = timestampNs
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 8)
        w.writeUInt64(timestampNs)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> Pong {
        var r = ByteReader(data)
        let ts = try r.readUInt64()
        try r.ensureEmpty()
        return Pong(timestampNs: ts)
    }
}

public struct SessionTakenOver: WireMessage {
    public static let messageType: MessageType = .sessionTakenOver

    public var byClientName: String

    public init(byClientName: String) {
        self.byClientName = byClientName
    }

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 2 + byClientName.utf8.count)
        try w.writeString16(byClientName)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> SessionTakenOver {
        var r = ByteReader(data)
        let byClientName = try r.readString16()
        try r.ensureEmpty()
        return SessionTakenOver(byClientName: byClientName)
    }
}

/// The host's current cursor in display pixels: top-down RGBA with
/// premultiplied alpha, `width * 4` bytes per row.
public struct CursorShape: WireMessage {
    public static let messageType: MessageType = .cursorShape

    public var width: UInt16
    public var height: UInt16
    public var hotX: UInt16
    public var hotY: UInt16
    public var pixels: Data

    public init(width: UInt16, height: UInt16, hotX: UInt16, hotY: UInt16, pixels: Data) {
        self.width = width
        self.height = height
        self.hotX = hotX
        self.hotY = hotY
        self.pixels = pixels
    }

    private func validate() throws {
        let sizes = 1...UInt16(WireConstants.maxCursorSize)
        guard sizes.contains(width), sizes.contains(height), hotX < width, hotY < height,
              pixels.count == Int(width) * Int(height) * 4 else {
            throw WireError.invalidCursorShape
        }
    }

    public func encodePayload() throws -> Data {
        try validate()
        var w = ByteWriter(capacity: 8 + pixels.count)
        w.writeUInt16(width)
        w.writeUInt16(height)
        w.writeUInt16(hotX)
        w.writeUInt16(hotY)
        w.writeData(pixels)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> CursorShape {
        var r = ByteReader(data)
        let shape = CursorShape(
            width: try r.readUInt16(),
            height: try r.readUInt16(),
            hotX: try r.readUInt16(),
            hotY: try r.readUInt16(),
            pixels: r.readRemainingData()
        )
        try shape.validate()
        return shape
    }
}

/// The UDP port and the keys for pictures and sound.
public struct MediaOffer: WireMessage {
    public static let messageType: MessageType = .mediaOffer

    public var port: UInt16
    public var session: UInt32
    public var hostToClient: Data
    public var clientToHost: Data

    public func encodePayload() throws -> Data {
        guard hostToClient.count == 32, clientToHost.count == 32 else { throw WireError.invalidNonceLength(hostToClient.count) }
        var w = ByteWriter(capacity: 70)
        w.writeUInt16(port)
        w.writeUInt32(session)
        w.writeData(hostToClient)
        w.writeData(clientToHost)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> MediaOffer {
        var r = ByteReader(data)
        let port = try r.readUInt16()
        let session = try r.readUInt32()
        let keys = r.readRemainingData()
        guard keys.count == 64 else { throw WireError.invalidNonceLength(keys.count) }
        return MediaOffer(port: port, session: session, hostToClient: Data(keys.prefix(32)), clientToHost: Data(keys.suffix(32)))
    }
}

/// Where pictures and sound travel from here on, and the numbers of the next.
public struct MediaSwitch: WireMessage {
    public static let messageType: MessageType = .mediaSwitch

    public var udp: Bool
    public var nextVideo: UInt32
    public var nextAudio: UInt32

    public func encodePayload() throws -> Data {
        var w = ByteWriter(capacity: 9)
        w.writeUInt8(udp ? 1 : 0)
        w.writeUInt32(nextVideo)
        w.writeUInt32(nextAudio)
        return w.data
    }

    public static func decodePayload(_ data: Data) throws -> MediaSwitch {
        var r = ByteReader(data)
        let udp = try r.readUInt8() == 1
        let message = MediaSwitch(udp: udp, nextVideo: try r.readUInt32(), nextAudio: try r.readUInt32())
        try r.ensureEmpty()
        return message
    }
}
