// SPDX-License-Identifier: GPL-2.0-or-later

import AudioToolbox
import CoreGraphics
import CoreMedia
import CoreVideo
import Foundation
import ScreenCaptureKit
import VideoToolbox

public enum EncoderError: Error, Equatable, CustomStringConvertible {
    case invalidNALLengthSize(Int)
    case truncatedNALU(offset: Int, length: Int, available: Int)
    case noDisplayAvailable
    case compressionSessionFailed(OSStatus)
    case blockBufferFailed(OSStatus)

    public var description: String {
        switch self {
        case .invalidNALLengthSize(let size):
            return "Unsupported NAL length field size: \(size)"
        case .truncatedNALU(let offset, let length, let available):
            return "Truncated NALU at offset \(offset): length \(length), available \(available)"
        case .noDisplayAvailable:
            return "No shareable display found via ScreenCaptureKit"
        case .compressionSessionFailed(let status):
            return "VTCompressionSession error (OSStatus \(status))"
        case .blockBufferFailed(let status):
            return "CMBlockBuffer copy error (OSStatus \(status))"
        }
    }
}

// MARK: - Pure Annex-B Converter

public enum AnnexBConverter {
    public static let startCode: [UInt8] = [0x00, 0x00, 0x00, 0x01]

    /// Converts AVCC/HVCC length-prefixed NAL units into an Annex-B byte stream
    /// prefixed by `00 00 00 01` start codes.
    public static func convertLengthPrefixedToAnnexB(
        _ payload: Data,
        nalLengthSize: Int,
        parameterSets: [Data],
        prependParameterSets: Bool
    ) throws -> Data {
        guard nalLengthSize == 1 || nalLengthSize == 2 || nalLengthSize == 4 else {
            throw EncoderError.invalidNALLengthSize(nalLengthSize)
        }

        let bytes = Array(payload)
        var extra = 0
        if prependParameterSets {
            for ps in parameterSets {
                extra += startCode.count + ps.count
            }
        }

        var output = Data()
        output.reserveCapacity(extra + bytes.count + 32)

        if prependParameterSets {
            for ps in parameterSets where !ps.isEmpty {
                output.append(contentsOf: startCode)
                output.append(ps)
            }
        }

        var offset = 0
        while offset < bytes.count {
            guard bytes.count - offset >= nalLengthSize else {
                throw EncoderError.truncatedNALU(
                    offset: offset,
                    length: nalLengthSize,
                    available: bytes.count - offset
                )
            }

            var nalLen = 0
            for i in 0..<nalLengthSize {
                nalLen = (nalLen << 8) | Int(bytes[offset + i])
            }
            offset += nalLengthSize

            guard bytes.count - offset >= nalLen else {
                throw EncoderError.truncatedNALU(
                    offset: offset,
                    length: nalLen,
                    available: bytes.count - offset
                )
            }

            if nalLen > 0 {
                output.append(contentsOf: startCode)
                output.append(contentsOf: bytes[offset..<(offset + nalLen)])
            }
            offset += nalLen
        }

        return output
    }
}

// MARK: - Pure Adaptive Bitrate Controller

public struct BitrateController: Equatable, Sendable {
    public let minBitrateKbps: Int
    public let maxBitrateKbps: Int
    public private(set) var currentBitrateKbps: Int

    public init(
        initialBitrateKbps: Int = 12_000,
        minBitrateKbps: Int = 500,
        maxBitrateKbps: Int = 40_000
    ) {
        self.minBitrateKbps = max(100, minBitrateKbps)
        self.maxBitrateKbps = max(self.minBitrateKbps, maxBitrateKbps)
        self.currentBitrateKbps = min(max(initialBitrateKbps, self.minBitrateKbps), self.maxBitrateKbps)
    }

    @discardableResult
    public mutating func apply(feedback: Feedback) -> Int {
        let clientCap = feedback.targetBitrateKbps > 0
            ? min(Int(clamping: feedback.targetBitrateKbps), maxBitrateKbps)
            : maxBitrateKbps
        let effectiveMax = max(minBitrateKbps, clientCap)

        var next = currentBitrateKbps
        if feedback.lossPermille >= 20 || feedback.rttMs >= 150 || feedback.queueDepth >= 6 {
            next = Int((Double(next) * 0.80).rounded())
        } else if feedback.lossPermille >= 5 || feedback.rttMs >= 100 || feedback.queueDepth >= 4 {
            next = Int((Double(next) * 0.90).rounded())
        } else if feedback.lossPermille == 0 && feedback.rttMs < 60 && feedback.queueDepth <= 2 {
            let step = min(max(next / 10, 250), 2000)
            next += step
        }

        currentBitrateKbps = min(max(next, minBitrateKbps), effectiveMax)
        return currentBitrateKbps
    }
}

// MARK: - Pure Float32 -> S16LE PCM Converter

public enum PCMConverter {
    public static func float32PlanarToS16LEInterleaved(channels: [[Float]]) -> Data {
        guard let first = channels.first, !first.isEmpty else { return Data() }
        let channelCount = channels.count
        let frameCount = channels.map(\.count).min() ?? 0
        guard frameCount > 0 else { return Data() }

        var bytes = [UInt8]()
        bytes.reserveCapacity(frameCount * channelCount * 2)
        for frame in 0..<frameCount {
            for ch in 0..<channelCount {
                appendSampleLE(channels[ch][frame], to: &bytes)
            }
        }
        return Data(bytes)
    }

    public static func float32InterleavedToS16LE(_ samples: [Float]) -> Data {
        guard !samples.isEmpty else { return Data() }
        var bytes = [UInt8]()
        bytes.reserveCapacity(samples.count * 2)
        for sample in samples {
            appendSampleLE(sample, to: &bytes)
        }
        return Data(bytes)
    }

    private static func appendSampleLE(_ sample: Float, to bytes: inout [UInt8]) {
        let clamped: Float
        if sample.isNaN {
            clamped = 0
        } else {
            clamped = min(max(sample, -1.0), 1.0)
        }
        let intSample = Int16((clamped * 32767.0).rounded())
        let bits = UInt16(bitPattern: intSample)
        bytes.append(UInt8(bits & 0xFF))
        bytes.append(UInt8((bits >> 8) & 0xFF))
    }
}

// MARK: - ScreenCaptureKit + VideoToolbox Encoder

public final class ScreenCaptureEncoder: NSObject, SCStreamOutput, SCStreamDelegate {
    private let lock = NSLock()
    private let captureQueue = DispatchQueue(label: "com.myvnc.host.capture", qos: .userInteractive)
    private let audioQueue = DispatchQueue(label: "com.myvnc.host.audio", qos: .userInteractive)

    private var stream: SCStream?
    private var compressionSession: VTCompressionSession?
    private var codec: VideoCodec
    private var width: Int
    private var height: Int
    private var fps: Int
    private var bitrateKbps: Int
    private var maxBitrateKbps: Int = 40_000
    /// What the viewer can take; the software encoder only does 4:2:0.
    private var wantedChroma: VideoChroma
    private var chroma: VideoChroma
    private var recovery = EncoderRecovery()
    private var refining = false
    private var captureAudio: Bool
    private let showsCursor: Bool
    private var activeDisplayID: CGDirectDisplayID = 0
    private var _excludedWindowIDs: Set<CGWindowID> = []
    private var forceNextKeyframe = false
    /// The session has not encoded a picture yet; the first is a keyframe.
    private var sessionFresh = true
    /// The keyframe that `keyframeLimited` is about has been encoded.
    private var keyframeDone = false
    /// The encoder's last answer was a picture, and not that it dropped one.
    private var pictureCameOut = false
    /// A picture was not sent, so those after it are of no use until `startOver`.
    private var discarding = false
    private var isStopping = false
    private var generation: UInt64 = 0
    private var sessionGeneration: UInt64 = 0

    public var onVideoFrame: ((VideoFrame) -> Void)?
    /// A picture went to the encoder and none came back: it drops some to keep
    /// the bitrate. Called on its thread.
    var onPictureDropped: (() -> Void)?
    public var onAudioFrame: ((AudioFrame) -> Void)?
    public var onStreamError: ((Error) -> Void)?
    public var onFrameActivity: ((Bool) -> Void)?
    /// Whether the connection can take another picture; nil for always. True
    /// means that the picture is encoded. Set before `start`, called on the
    /// capture queue.
    public var admitsPicture: (() -> Bool)?
    public var onLog: ((String) -> Void)?
    /// Tests: swallows the answers of the encoder in use when it returns true.
    var losesOutput: ((EncoderRecovery.Mode) -> Bool)?

    /// The viewer decodes AAC. Set before `start`.
    var sendsAAC = false
    private var compressor: AudioCompressor? // the audio queue's

    // Capture queue only.
    private var keyframeLimited = false
    private var limitedKbps = 0
    private var startedOverAt = -TimeInterval.infinity
    private var congested = false
    private var hold = PictureHold<CMSampleBuffer>()
    private var budget = PictureBudget()
    private var holdPollScheduled = false
    private var dropRetryScheduled = false
    private var refiner = StillRefiner()
    private var refineToken = 0
    private var lastPicture: CVImageBuffer?
    private var recoveryCheckScheduled = false

    public var excludedWindowIDs: Set<CGWindowID> {
        get {
            lock.lock()
            defer { lock.unlock() }
            return _excludedWindowIDs
        }
        set {
            updateExcludedWindowIDs(newValue)
        }
    }

    public init(
        codec: VideoCodec,
        chroma: VideoChroma = .yuv420,
        width: Int,
        height: Int,
        fps: Int,
        bitrateKbps: Int = 12_000,
        captureAudio: Bool = true,
        showsCursor: Bool = true
    ) {
        self.codec = codec
        self.wantedChroma = codec == .hevc ? chroma : .yuv420
        self.chroma = self.wantedChroma
        self.width = max(DisplayBounds.minWidth, width & ~1)
        self.height = max(DisplayBounds.minHeight, height & ~1)
        self.fps = min(max(fps, DisplayBounds.minRefreshHz), DisplayBounds.maxRefreshHz)
        self.bitrateKbps = max(500, bitrateKbps)
        self.captureAudio = captureAudio
        self.showsCursor = showsCursor
        super.init()
    }

    deinit {
        lock.lock()
        isStopping = true
        let session = compressionSession
        compressionSession = nil
        lock.unlock()
        if let session {
            VTCompressionSessionInvalidate(session)
        }
    }

    public func start(displayID: CGDirectDisplayID) async throws {
        lock.lock()
        generation &+= 1
        let myGen = generation
        isStopping = false
        let previousStream = stream
        stream = nil
        let previousSession = compressionSession
        compressionSession = nil
        let currentConfig = (codec, width, height, fps, bitrateKbps, captureAudio)
        lock.unlock()

        try await startInternal(
            displayID: displayID,
            generation: myGen,
            previousStream: previousStream,
            previousSession: previousSession,
            config: currentConfig
        )
    }

    private func startInternal(
        displayID: CGDirectDisplayID,
        generation myGen: UInt64,
        previousStream: SCStream?,
        previousSession: VTCompressionSession?,
        config currentConfig: (codec: VideoCodec, width: Int, height: Int, fps: Int, bitrateKbps: Int, captureAudio: Bool)
    ) async throws {
        if let previousStream {
            try? await previousStream.stopCapture()
        }
        if let previousSession {
            captureQueue.sync {
                Self.finishAndInvalidate(session: previousSession)
            }
        }
        guard isActiveGeneration(myGen) else { return }

        // Newly created CGVirtualDisplay instances can take 50-300ms to appear in
        // SCShareableContent. Poll briefly so we capture the intended display rather
        // than silently falling back to a transient/dying display (such as an ARD
        // virtual display about to be torn down).
        var matchedDisplay: SCDisplay?
        var matchedContent: SCShareableContent?
        var fallbackDisplay: SCDisplay?
        var fallbackContent: SCShareableContent?
        for attempt in 0..<10 {
            let content = try await SCShareableContent.excludingDesktopWindows(false, onScreenWindowsOnly: true)
            guard isActiveGeneration(myGen) else { return }
            if let exact = content.displays.first(where: { $0.displayID == displayID }) {
                matchedDisplay = exact
                matchedContent = content
                break
            }
            fallbackDisplay = content.displays.first
            fallbackContent = content
            if attempt < 9 {
                try? await Task.sleep(nanoseconds: 100_000_000)
                guard isActiveGeneration(myGen) else { return }
            }
        }
        guard let display = matchedDisplay ?? fallbackDisplay else {
            throw EncoderError.noDisplayAvailable
        }

        let contentForFilter = matchedDisplay != nil ? matchedContent : fallbackContent
        let excludedIDs = excludedWindowIDs
        let excludedWindows: [SCWindow]
        if let contentForFilter, !excludedIDs.isEmpty {
            excludedWindows = contentForFilter.windows.filter { excludedIDs.contains($0.windowID) }
        } else {
            excludedWindows = []
        }

        let filter = SCContentFilter(display: display, excludingWindows: excludedWindows)
        let newSession = try openSession()
        let streamConfig = makeStreamConfiguration(
            width: currentConfig.width,
            height: currentConfig.height,
            fps: currentConfig.fps,
            captureAudio: currentConfig.captureAudio
        )

        lock.lock()
        guard generation == myGen && !isStopping else {
            lock.unlock()
            captureQueue.sync {
                Self.finishAndInvalidate(session: newSession)
            }
            return
        }
        activeDisplayID = display.displayID
        compressionSession = newSession
        sessionGeneration = myGen
        forceNextKeyframe = true
        recovery.restart()
        lock.unlock()

        do {
            let newStream = SCStream(filter: filter, configuration: streamConfig, delegate: self)
            try newStream.addStreamOutput(self, type: .screen, sampleHandlerQueue: captureQueue)
            if currentConfig.captureAudio {
                try newStream.addStreamOutput(self, type: .audio, sampleHandlerQueue: audioQueue)
            }

            if let orphan = takeSessionIfNotActive(generation: myGen) {
                captureQueue.sync {
                    Self.finishAndInvalidate(session: orphan)
                }
                return
            }

            try await newStream.startCapture()

            lock.lock()
            if generation != myGen || isStopping {
                var orphan: VTCompressionSession?
                if sessionGeneration == myGen {
                    orphan = compressionSession
                    compressionSession = nil
                }
                lock.unlock()
                try? await newStream.stopCapture()
                if let orphan {
                    captureQueue.sync {
                        Self.finishAndInvalidate(session: orphan)
                    }
                }
                return
            }
            stream = newStream
            lock.unlock()
        } catch {
            let orphan = takeSessionIfOwned(generation: myGen)
            if let orphan {
                captureQueue.sync {
                    Self.finishAndInvalidate(session: orphan)
                }
            }
            throw error
        }
    }

    public func stop() async {
        _ = await stopReturningGeneration()
    }

    private func stopReturningGeneration() async -> UInt64 {
        lock.lock()
        generation &+= 1
        let stopGen = generation
        isStopping = true
        let activeStream = stream
        stream = nil
        let oldSession = compressionSession
        compressionSession = nil
        lock.unlock()

        if let activeStream {
            try? await activeStream.stopCapture()
        }

        captureQueue.sync {
            hold.clear()
            budget = PictureBudget()
            refiner = StillRefiner()
            refineToken += 1
            lastPicture = nil
            if let oldSession {
                Self.finishAndInvalidate(session: oldSession)
            }
        }
        return stopGen
    }

    public func reconfigure(displayID: CGDirectDisplayID, width: Int, height: Int, fps: Int) async throws {
        let stoppedGen = await stopReturningGeneration()

        lock.lock()
        guard generation == stoppedGen else {
            lock.unlock()
            return
        }
        self.width = max(DisplayBounds.minWidth, width & ~1)
        self.height = max(DisplayBounds.minHeight, height & ~1)
        self.fps = min(max(fps, DisplayBounds.minRefreshHz), DisplayBounds.maxRefreshHz)
        self.forceNextKeyframe = true
        generation &+= 1
        let myGen = generation
        isStopping = false
        let previousStream = stream
        stream = nil
        let previousSession = compressionSession
        compressionSession = nil
        let currentConfig = (codec, self.width, self.height, self.fps, bitrateKbps, captureAudio)
        lock.unlock()

        try await startInternal(
            displayID: displayID,
            generation: myGen,
            previousStream: previousStream,
            previousSession: previousSession,
            config: currentConfig
        )
    }

    public func updateExcludedWindowIDs(_ ids: Set<CGWindowID>) {
        lock.lock()
        let changed = _excludedWindowIDs != ids
        _excludedWindowIDs = ids
        let activeStream = stream
        let displayID = activeDisplayID
        let myGen = generation
        let stopping = isStopping
        lock.unlock()

        guard changed, !stopping, let activeStream, displayID != 0 else { return }
        Task { [weak self] in
            guard let self, self.isActiveGeneration(myGen) else { return }
            guard let content = try? await SCShareableContent.excludingDesktopWindows(false, onScreenWindowsOnly: true) else {
                return
            }
            guard self.isActiveGeneration(myGen) else { return }
            guard let display = content.displays.first(where: { $0.displayID == displayID }) ?? content.displays.first else {
                return
            }
            let currentIDs = self.excludedWindowIDs
            let excludedWindows = currentIDs.isEmpty ? [] : content.windows.filter { currentIDs.contains($0.windowID) }
            let filter = SCContentFilter(display: display, excludingWindows: excludedWindows)
            try? await activeStream.updateContentFilter(filter)
        }
    }

    public func setTargetFPS(_ targetFPS: Int) {
        let clamped = min(max(targetFPS, 1), DisplayBounds.maxRefreshHz)
        lock.lock()
        guard clamped != fps else {
            lock.unlock()
            return
        }
        fps = clamped
        let activeStream = stream
        let currentWidth = width
        let currentHeight = height
        let currentAudio = captureAudio
        let myGen = generation
        let stopping = isStopping
        lock.unlock()

        guard !stopping else { return }

        if let activeStream {
            let updatedConfig = makeStreamConfiguration(
                width: currentWidth,
                height: currentHeight,
                fps: clamped,
                captureAudio: currentAudio
            )
            Task { [weak self] in
                guard let self, self.isActiveGeneration(myGen) else { return }
                try? await activeStream.updateConfiguration(updatedConfig)
            }
        }

        captureQueue.async { [weak self] in
            guard let self else { return }
            self.lock.lock()
            guard let session = self.compressionSession, !self.isStopping else {
                self.lock.unlock()
                return
            }
            let currentFPS = self.fps
            self.lock.unlock()
            VTSessionSetProperty(
                session,
                key: kVTCompressionPropertyKey_ExpectedFrameRate,
                value: NSNumber(value: currentFPS)
            )
        }
    }

    public func forceKeyframe() {
        captureQueue.async { [weak self] in
            guard let self else { return }
            self.lock.lock()
            guard !self.isStopping else {
                self.lock.unlock()
                return
            }
            // Only the first picture of a session keeps to a limit for sure.
            let narrow = min(self.scaledBitrateLocked, self.recentWay?() ?? .max) < Self.narrowKbps
            if narrow, !self.sessionFresh, self.compressionSession != nil {
                self.lock.unlock()
                // One that was just sent is still on its way. The viewer asks again.
                if !self.startedOverLately { self.startOverNow() }
                return
            }
            self.forceNextKeyframe = true
            self.lock.unlock()
            // A still screen gives no new picture to carry it.
            if let picture = self.lastPicture, self.hold.held == nil {
                self.encode(picture, pts: CMClockGetTime(CMClockGetHostTimeClock()), duration: .invalid)
            }
        }
    }

    public func updateBitrate(kbps: Int) {
        let clamped = min(max(500, kbps), maxBitrateKbps)
        lock.lock()
        bitrateKbps = clamped
        guard !isStopping else {
            lock.unlock()
            return
        }
        lock.unlock()

        captureQueue.async { [weak self] in
            guard let self else { return }
            self.lock.lock()
            guard let session = self.compressionSession, !self.isStopping else {
                self.lock.unlock()
                return
            }
            let target = self.scaledBitrateLocked
            self.lock.unlock()
            VTSessionSetProperty(
                session,
                key: kVTCompressionPropertyKey_AverageBitRate,
                value: NSNumber(value: target * 1000)
            )
        }
    }

    /// The bitrate after `budget`, raised for a still picture. Capture queue
    /// only, with the lock held.
    private var scaledBitrateLocked: Int {
        max(500, Int(Double(bitrateKbps) * budget.scale * (refining ? StillRefiner.boost : 1)))
    }

    private func makeStreamConfiguration(
        width: Int,
        height: Int,
        fps: Int,
        captureAudio: Bool
    ) -> SCStreamConfiguration {
        let streamConfig = SCStreamConfiguration()
        streamConfig.width = width
        streamConfig.height = height
        streamConfig.minimumFrameInterval = CMTime(value: 1, timescale: CMTimeScale(max(1, fps)))
        // ScreenCaptureKit has no 8-bit 4:4:4 format; the encoder converts BGRA.
        streamConfig.pixelFormat = wantedChroma == .yuv444
            ? kCVPixelFormatType_32BGRA
            : kCVPixelFormatType_420YpCbCr8BiPlanarFullRange
        streamConfig.showsCursor = showsCursor
        // Two pictures in the encoder, one held, one kept to refine, three to
        // capture into: without a free one, the last picture before the
        // screen stops is lost.
        streamConfig.queueDepth = 7
        streamConfig.capturesAudio = captureAudio
        if captureAudio {
            streamConfig.sampleRate = 48_000
            streamConfig.channelCount = 2
            streamConfig.excludesCurrentProcessAudio = true
        }
        return streamConfig
    }

    // MARK: - SCStreamOutput / SCStreamDelegate

    public func stream(_ stream: SCStream, didOutputSampleBuffer sampleBuffer: CMSampleBuffer, of type: SCStreamOutputType) {
        guard CMSampleBufferIsValid(sampleBuffer) else { return }
        switch type {
        case .screen:
            handleScreenSampleBuffer(sampleBuffer)
        case .audio:
            handleAudioSampleBuffer(sampleBuffer)
        @unknown default:
            break
        }
    }

    private func handleScreenSampleBuffer(_ sampleBuffer: CMSampleBuffer) {
        let changed = sampleBufferHasScreenActivity(sampleBuffer)
        onFrameActivity?(changed)
        guard changed else { return }
        refineToken += 1 // ends the refinement of the picture before
        refiner.changed(share: changedShare(sampleBuffer))
        budget.pictureCaptured()
        if budget.update() {
            lock.lock()
            let kbps = bitrateKbps
            lock.unlock()
            updateBitrate(kbps: kbps)
        }
        if let ready = hold.offer(sampleBuffer, open: canEncode()) {
            budget.pictureAdmitted()
            encodeVideoSampleBuffer(ready)
        } else {
            scheduleHoldPoll()
        }
    }

    // MARK: - Synthetic input (tests)

    /// Starts the encoder without a capture stream; `feed` supplies pictures.
    func startWithoutCapture() throws {
        let session = try openSession()
        lock.lock()
        recovery.restart()
        generation &+= 1
        sessionGeneration = generation
        compressionSession = session
        isStopping = false
        forceNextKeyframe = true
        lock.unlock()
    }

    func feed(_ sampleBuffer: CMSampleBuffer) {
        captureQueue.async { [weak self] in self?.handleScreenSampleBuffer(sampleBuffer) }
    }

    /// Encodes the held picture as soon as the gate opens. The screen may have
    /// stopped changing, so no later capture is sure to do it.
    private func scheduleHoldPoll() {
        guard !holdPollScheduled else { return }
        holdPollScheduled = true
        captureQueue.asyncAfter(deadline: .now() + .milliseconds(10)) { [weak self] in
            guard let self else { return }
            self.holdPollScheduled = false
            self.pollHold()
        }
    }

    private func pollHold() {
        guard hold.held != nil else { return }
        if let ready = hold.poll(open: canEncode()) {
            budget.pictureAdmitted()
            encodeVideoSampleBuffer(ready)
        } else {
            scheduleHoldPoll()
        }
    }

    /// Whether a picture may go to the encoder now. The hardware slows down after
    /// a few seconds of work; without a limit pictures queue up in it, each later
    /// than the one before.
    private func canEncode() -> Bool {
        lock.lock()
        let room = recovery.waiting < Self.encoderDepth
        lock.unlock()
        return room && (admitsPicture?() ?? true)
    }

    /// Tests.
    var picturesInEncoder: Int {
        lock.lock()
        defer { lock.unlock() }
        return recovery.waiting
    }

    /// Two keep the hardware busy; more only wait in it.
    private static let encoderDepth = 2

    private func sampleBufferHasScreenActivity(_ sampleBuffer: CMSampleBuffer) -> Bool {
        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false) as? [[SCStreamFrameInfo: Any]],
           let first = attachments.first,
           let statusRaw = first[.status] as? Int,
           let status = SCFrameStatus(rawValue: statusRaw) {
            return status == .complete
        }
        return CMSampleBufferGetImageBuffer(sampleBuffer) != nil
    }

    /// The part of the picture that changed, from 0 to 1.
    private func changedShare(_ sampleBuffer: CMSampleBuffer) -> Double {
        guard let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false) as? [[SCStreamFrameInfo: Any]],
              let rects = attachments.first?[.dirtyRects] as? [Any],
              let image = CMSampleBufferGetImageBuffer(sampleBuffer) else {
            return 1
        }
        let total = Double(CVPixelBufferGetWidth(image) * CVPixelBufferGetHeight(image))
        let dirty = rects.reduce(0.0) { sum, item in
            guard let rect = CGRect(dictionaryRepresentation: item as! CFDictionary) else { return sum }
            return sum + Double(rect.width * rect.height)
        }
        return total > 0 ? dirty / total : 1
    }

    // MARK: - Still pictures

    /// Encodes the last picture again a few times, each time finer. Called once
    /// the screen has stopped changing; the next change ends it.
    public func refineStill() {
        captureQueue.async { [weak self] in
            guard let self else { return }
            self.refineToken += 1
            self.refineStep(self.refineToken)
        }
    }

    private func refineStep(_ token: Int) {
        guard token == refineToken, refiner.left > 0, let picture = lastPicture else {
            if token == refineToken { setRefining(false) }
            return
        }
        // A closed gate means that the link has no room; try again later.
        if hold.held == nil, canEncode() {
            setRefining(true)
            refiner.passDone()
            encode(picture, pts: CMClockGetTime(CMClockGetHostTimeClock()), duration: .invalid)
        }
        captureQueue.asyncAfter(deadline: .now() + StillRefiner.interval) { [weak self] in
            self?.refineStep(token)
        }
    }

    private func setRefining(_ on: Bool) {
        lock.lock()
        guard refining != on, let session = compressionSession, !isStopping else {
            if isStopping { refining = false }
            lock.unlock()
            return
        }
        refining = on
        let target = scaledBitrateLocked
        lock.unlock()
        VTSessionSetProperty(
            session,
            key: kVTCompressionPropertyKey_AverageBitRate,
            value: NSNumber(value: target * 1000)
        )
    }

    // MARK: - Encoder recovery

    /// Makes a session for the encoder that `recovery` chose, and sets `chroma`.
    private func openSession() throws -> VTCompressionSession {
        lock.lock()
        let hardware = recovery.mode == .hardware
        let config = (codec, width, height, fps, bitrateKbps)
        let wanted = hardware ? wantedChroma : .yuv420
        lock.unlock()
        func create(_ chroma: VideoChroma) throws -> VTCompressionSession {
            try Self.createCompressionSession(
                owner: self, codec: config.0, chroma: chroma, hardware: hardware,
                width: config.1, height: config.2, fps: config.3, bitrateKbps: config.4
            )
        }
        var used = wanted
        let session: VTCompressionSession
        do {
            session = try create(wanted)
        } catch where wanted == .yuv444 {
            onLog?("This Mac cannot encode 4:4:4 video (\(error)); using 4:2:0")
            used = .yuv420
            session = try create(.yuv420)
        }
        lock.lock()
        sessionFresh = true
        chroma = used
        if hardware { wantedChroma = used }
        lock.unlock()
        return session
    }

    /// Looks for a silent encoder while an answer is due. Capture queue only.
    private func scheduleRecoveryCheck() {
        guard !recoveryCheckScheduled else { return }
        recoveryCheckScheduled = true
        captureQueue.asyncAfter(deadline: .now() + EncoderRecovery.retry) { [weak self] in
            guard let self else { return }
            self.recoveryCheckScheduled = false
            self.lock.lock()
            let running = self.compressionSession != nil && !self.isStopping
            let due = running && self.recovery.needsRestart(at: SendGate.now())
            let waiting = running && self.recovery.isWaiting
            self.lock.unlock()
            if due {
                self.restartSession()
            } else if waiting {
                self.scheduleRecoveryCheck()
            }
        }
    }

    /// What the link carries while it is short of room, in kbit/s, or nil.
    var recentWay: (() -> Int?)?
    /// Whether pictures were held for long until now.
    var wasHeldLong: (() -> Bool)?

    /// Limits the size of every picture, and not only of keyframes.
    func setCongested(_ on: Bool) {
        captureQueue.async { [weak self] in self?.congested = on }
    }

    /// Starts over with a small keyframe, when the pictures sent so far will not
    /// arrive in time. A session that is kept would spend what it saved while
    /// pictures were held on the next one, which then takes seconds.
    func startOver() {
        captureQueue.async { [weak self] in
            guard let self else { return }
            self.lock.lock()
            guard self.compressionSession != nil, !self.isStopping else {
                self.lock.unlock()
                return
            }
            self.lock.unlock()
            self.startOverNow()
        }
    }

    /// Capture queue only.
    private func startOverNow() {
        lock.lock()
        recovery.restart()
        lock.unlock()
        budget = PictureBudget()
        startedOverAt = SendGate.now()
        replaceSession()
    }

    private var startedOverLately: Bool { SendGate.now() - startedOverAt < 1 }

    /// Whether a picture would take so long that a new keyframe is there sooner.
    /// Nothing limits the size of a picture for sure but not to send it. A
    /// keyframe always goes, so this ends.
    private func isTooLarge(_ bytes: Int) -> Bool {
        guard bytes > Self.smallKeyframe, let way = recentWay?(), way < Self.narrowKbps else { return false }
        return Double(bytes) > Double(way) * 125 * 0.8
    }

    /// More than a keyframe with a limit takes.
    private static let smallKeyframe = 200_000

    /// Goes on with a new session after a failure.
    private func restartSession() {
        lock.lock()
        let silent = recovery.isWaiting
        let mode = recovery.restart(at: SendGate.now())
        lock.unlock()
        onLog?((silent ? "Video encoder stopped answering; " : "")
            + (mode == .hardware ? "starting the hardware encoder" : "using the software encoder"))
        replaceSession()
    }

    /// Replaces the session and encodes the newest picture, as a keyframe.
    private func replaceSession() {
        lock.lock()
        let myGen = generation
        lock.unlock()
        let new: VTCompressionSession
        do {
            new = try openSession()
        } catch {
            onLog?("Video encoder: \(error)")
            lock.lock()
            recovery.failed(at: SendGate.now())
            lock.unlock()
            scheduleRecoveryCheck()
            return
        }
        lock.lock()
        let current = generation == myGen && !isStopping
        let unused = current ? compressionSession : new
        if current {
            compressionSession = new
            sessionGeneration = myGen
            forceNextKeyframe = true
            refining = false
            discarding = false
        }
        lock.unlock()
        // Waiting for a stuck session could take the capture queue with it. The
        // closure keeps self alive: the session's callback refers to it.
        if let unused {
            DispatchQueue.global().async { [self] in
                withExtendedLifetime(self) { VTCompressionSessionInvalidate(unused) }
            }
        }
        guard current else { return }
        if let held = hold.poll(open: true) {
            encodeVideoSampleBuffer(held)
        } else if let lastPicture {
            encode(lastPicture, pts: CMClockGetTime(CMClockGetHostTimeClock()), duration: .invalid)
        }
    }

    public func stream(_ stream: SCStream, didStopWithError error: Error) {
        lock.lock()
        let stopping = isStopping
        lock.unlock()
        guard !stopping else { return }
        onStreamError?(error)
    }

    // MARK: - Video Encoding

    private func isActiveGeneration(_ gen: UInt64) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        return generation == gen && !isStopping
    }

    private func takeSessionIfOwned(generation myGen: UInt64) -> VTCompressionSession? {
        lock.lock()
        defer { lock.unlock() }
        guard sessionGeneration == myGen else { return nil }
        let orphan = compressionSession
        compressionSession = nil
        return orphan
    }

    private func takeSessionIfNotActive(generation myGen: UInt64) -> VTCompressionSession? {
        lock.lock()
        defer { lock.unlock() }
        guard generation != myGen || isStopping else { return nil }
        guard sessionGeneration == myGen else { return nil }
        let orphan = compressionSession
        compressionSession = nil
        return orphan
    }

    private static func createCompressionSession(
        owner: ScreenCaptureEncoder,
        codec: VideoCodec,
        chroma: VideoChroma,
        hardware: Bool,
        width: Int,
        height: Int,
        fps: Int,
        bitrateKbps: Int
    ) throws -> VTCompressionSession {
        let codecType: CMVideoCodecType = (codec == .hevc) ? kCMVideoCodecType_HEVC : kCMVideoCodecType_H264
        let encoderSpec: [String: Any] = [
            kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder as String: hardware,
        ]

        var sessionOut: VTCompressionSession?
        let refcon = Unmanaged.passUnretained(owner).toOpaque()
        let status = VTCompressionSessionCreate(
            allocator: kCFAllocatorDefault,
            width: Int32(width),
            height: Int32(height),
            codecType: codecType,
            encoderSpecification: encoderSpec as CFDictionary,
            imageBufferAttributes: nil,
            compressedDataAllocator: nil,
            outputCallback: Self.vtOutputCallback,
            refcon: refcon,
            compressionSessionOut: &sessionOut
        )

        guard status == noErr, let session = sessionOut else {
            throw EncoderError.compressionSessionFailed(status)
        }

        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_RealTime, value: kCFBooleanTrue)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AllowFrameReordering, value: kCFBooleanFalse)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_AverageBitRate, value: NSNumber(value: bitrateKbps * 1000))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ExpectedFrameRate, value: NSNumber(value: fps))
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: Self.keyframeInterval))
        // BGRA pictures carry no matrix; without these the viewer has to guess.
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ColorPrimaries, value: kCVImageBufferColorPrimaries_ITU_R_709_2)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_TransferFunction, value: kCVImageBufferTransferFunction_ITU_R_709_2)
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_YCbCrMatrix, value: kCVImageBufferYCbCrMatrix_ITU_R_709_2)
        // Costs about 3 dB while the picture moves, and works only before the
        // first picture. Without it the hardware does 4K at half of 60 fps.
        if width * height * fps > Self.fullQualityPixelRate {
            VTSessionSetProperty(session, key: kVTCompressionPropertyKey_PrioritizeEncodingSpeedOverQuality, value: kCFBooleanTrue)
        }
        let profile = switch (codec, chroma) {
        case (.hevc, .yuv444): hevcMain444
        case (.hevc, _): kVTProfileLevel_HEVC_Main_AutoLevel
        default: kVTProfileLevel_H264_High_AutoLevel
        }
        let profileStatus = VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: profile)
        if chroma == .yuv444 {
            // Without the profile the pictures would be 4:2:0, and in software too slow.
            var value: CFTypeRef?
            VTSessionCopyProperty(
                session, key: kVTCompressionPropertyKey_UsingHardwareAcceleratedVideoEncoder,
                allocator: nil, valueOut: &value
            )
            guard profileStatus == noErr, value as? Bool == true else {
                VTCompressionSessionInvalidate(session)
                throw EncoderError.compressionSessionFailed(profileStatus)
            }
        }

        // Not prepared here: the limit for a small first keyframe would come too late.
        return session
    }

    /// Pixels a second the hardware encodes at full quality: 2560x1440 at 60 fps
    /// on an M2 Pro, with some room.
    private static let fullQualityPixelRate = 250_000_000

    /// VideoToolbox has this profile, but no public constant for it.
    private static let hevcMain444 = "HEVC_Main444_AutoLevel" as CFString

    /// Pictures between keyframes. Nothing gets lost on the way, and the viewer
    /// asks for a keyframe when it needs one: regular ones only cost quality.
    private static let keyframeInterval = 36_000

    private static func finishAndInvalidate(session: VTCompressionSession) {
        VTCompressionSessionCompleteFrames(session, untilPresentationTimeStamp: .invalid)
        VTCompressionSessionInvalidate(session)
    }

    private func encodeVideoSampleBuffer(_ sampleBuffer: CMSampleBuffer) {
        guard let imageBuffer = CMSampleBufferGetImageBuffer(sampleBuffer) else { return }
        lastPicture = imageBuffer
        setRefining(false)
        if wasHeldLong?() == true, !startedOverLately, let way = recentWay?(), way < Self.narrowKbps {
            hold.clear()
            return startOverNow()
        }
        encode(
            imageBuffer,
            pts: CMSampleBufferGetPresentationTimeStamp(sampleBuffer),
            duration: CMSampleBufferGetDuration(sampleBuffer)
        )
    }

    /// Capture queue only.
    private func encode(_ imageBuffer: CVImageBuffer, pts: CMTime, duration: CMTime) {
        let way = recentWay?()
        lock.lock()
        guard let session = compressionSession, !isStopping else {
            lock.unlock()
            return
        }
        let wantKeyframe = forceNextKeyframe
        forceNextKeyframe = false
        let kbps = min(scaledBitrateLocked, way ?? .max)
        let limits = (wantKeyframe || sessionFresh || congested) && kbps < Self.narrowKbps
        let fresh = sessionFresh
        let unlimits = keyframeLimited && !limits && (keyframeDone || sessionFresh)
        sessionFresh = false
        if limits, wantKeyframe || fresh { keyframeDone = false }
        recovery.submitted(at: SendGate.now())
        let epoch = recovery.epoch
        lock.unlock()

        if unlimits || limits && (fresh || !keyframeLimited || limitedKbps != kbps) {
            keyframeLimited = limits
            limitedKbps = kbps
            limitRate(of: session, kbps: limits ? kbps : nil)
        }

        var frameProps: CFDictionary?
        if wantKeyframe {
            frameProps = [kVTEncodeFrameOptionKey_ForceKeyFrame as String: true] as CFDictionary
        }

        let status = VTCompressionSessionEncodeFrame(
            session,
            imageBuffer: imageBuffer,
            presentationTimeStamp: pts,
            duration: duration,
            frameProperties: frameProps,
            sourceFrameRefcon: UnsafeMutableRawPointer(bitPattern: epoch),
            infoFlagsOut: nil
        )
        if status != noErr {
            lock.lock()
            recovery.failed(at: SendGate.now())
            lock.unlock()
        }
        scheduleRecoveryCheck()
    }

    /// A keyframe of a desktop takes 0.6 to 1 MB at any bitrate: seconds on a
    /// narrow link. The limit makes it 5 to 10 times smaller and coarse, and the
    /// next pictures repair that. It must go after the keyframe, as it costs
    /// moving pictures 2 to 12 dB.
    private func limitRate(of session: VTCompressionSession, kbps: Int?) {
        let limit: [Any] = kbps.map { [$0 * 125 / 2, 0.5] } ?? [100_000_000, 1.0]
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_DataRateLimits, value: limit as CFArray)
    }

    /// Below this a keyframe without a limit takes about a second.
    private static let narrowKbps = 8000

    private static let vtOutputCallback: VTCompressionOutputCallback = { refcon, frameRefcon, status, _, sampleBuffer in
        guard let refcon else { return }
        let encoder = Unmanaged<ScreenCaptureEncoder>.fromOpaque(refcon).takeUnretainedValue()
        let accepted = encoder.accepts(status: status, epoch: Int(bitPattern: frameRefcon))
        encoder.captureQueue.async { [weak encoder] in encoder?.pollHold() }
        encoder.lock.lock()
        encoder.pictureCameOut = accepted && sampleBuffer != nil
        encoder.lock.unlock()
        guard accepted, let sampleBuffer else {
            encoder.onPictureDropped?()
            encoder.captureQueue.async { [weak encoder] in encoder?.replaceDropped() }
            return
        }
        encoder.handleEncodedSampleBuffer(sampleBuffer)
    }

    /// The encoder dropped a picture. If it was the newest, and the screen has
    /// stopped, no other would show what is on it now.
    private func replaceDropped() {
        guard !dropRetryScheduled else { return }
        dropRetryScheduled = true
        captureQueue.asyncAfter(deadline: .now() + .milliseconds(50)) { [weak self] in
            guard let self else { return }
            self.dropRetryScheduled = false
            self.lock.lock()
            let busy = self.recovery.isWaiting || self.pictureCameOut
            self.lock.unlock()
            guard !busy, self.hold.held == nil, let picture = self.lastPicture else { return }
            guard self.canEncode() else { return self.replaceDropped() }
            self.encode(picture, pts: CMClockGetTime(CMClockGetHostTimeClock()), duration: .invalid)
        }
    }

    /// Records the encoder's answer; whether it is a picture to send.
    private func accepts(status: OSStatus, epoch: Int) -> Bool {
        lock.lock()
        defer { lock.unlock() }
        if let losesOutput, losesOutput(recovery.mode) { return false }
        guard recovery.answered(epoch: epoch, at: SendGate.now()) else { return false }
        if status != noErr { recovery.failed(at: SendGate.now()) }
        return status == noErr
    }

    private func handleEncodedSampleBuffer(_ sampleBuffer: CMSampleBuffer) {
        lock.lock()
        let stopping = isStopping
        let currentCodec = codec
        let currentChroma = chroma
        let discards = discarding
        lock.unlock()
        guard !stopping else { return }
        guard !discards else {
            onPictureDropped?()
            return
        }

        guard CMSampleBufferDataIsReady(sampleBuffer),
              let formatDesc = CMSampleBufferGetFormatDescription(sampleBuffer),
              let dataBuffer = CMSampleBufferGetDataBuffer(sampleBuffer) else {
            return
        }

        var isKeyframe = true
        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false),
           CFArrayGetCount(attachments) > 0,
           let rawDict = CFArrayGetValueAtIndex(attachments, 0) {
            let dict = unsafeBitCast(rawDict, to: CFDictionary.self)
            var value: UnsafeRawPointer?
            if CFDictionaryGetValueIfPresent(
                dict,
                Unmanaged.passUnretained(kCMSampleAttachmentKey_NotSync).toOpaque(),
                &value
            ), let value {
                let notSync = Unmanaged<CFBoolean>.fromOpaque(value).takeUnretainedValue()
                isKeyframe = !CFBooleanGetValue(notSync)
            }
        }

        if isKeyframe {
            lock.lock()
            keyframeDone = true
            lock.unlock()
        }

        if !isKeyframe, isTooLarge(CMBlockBufferGetDataLength(dataBuffer)) {
            lock.lock()
            discarding = true
            lock.unlock()
            onPictureDropped?()
            startOver()
            return
        }

        let (parameterSets, nalLengthSize) = extractParameterSets(formatDesc: formatDesc, codec: currentCodec)
        let totalLength = CMBlockBufferGetDataLength(dataBuffer)
        guard totalLength > 0 else { return }

        var rawPayload = Data(count: totalLength)
        let copyStatus = rawPayload.withUnsafeMutableBytes { rawBuf -> OSStatus in
            guard let base = rawBuf.baseAddress else { return kCMBlockBufferBadPointerParameterErr }
            return CMBlockBufferCopyDataBytes(dataBuffer, atOffset: 0, dataLength: totalLength, destination: base)
        }
        guard copyStatus == kCMBlockBufferNoErr else { return }

        guard let annexB = try? AnnexBConverter.convertLengthPrefixedToAnnexB(
            rawPayload,
            nalLengthSize: nalLengthSize,
            parameterSets: parameterSets,
            prependParameterSets: isKeyframe
        ) else {
            return
        }

        let dims = CMVideoFormatDescriptionGetDimensions(formatDesc)
        let frameW = UInt16(clamping: max(0, Int(dims.width)))
        let frameH = UInt16(clamping: max(0, Int(dims.height)))
        let ptsUs = sampleBufferPTSMicroseconds(sampleBuffer)
        let videoFlags: UInt8 = isKeyframe ? VideoFrame.flagKeyframe : 0

        let frame = VideoFrame(
            ptsUs: ptsUs,
            codec: currentCodec,
            chroma: currentChroma,
            videoFlags: videoFlags,
            width: frameW,
            height: frameH,
            bitstream: annexB
        )
        onVideoFrame?(frame)
    }

    private func extractParameterSets(
        formatDesc: CMFormatDescription,
        codec: VideoCodec
    ) -> (sets: [Data], nalLengthSize: Int) {
        var count = 0
        var nalLengthHeader: Int32 = 4

        let queryStatus: OSStatus
        if codec == .hevc {
            queryStatus = CMVideoFormatDescriptionGetHEVCParameterSetAtIndex(
                formatDesc,
                parameterSetIndex: 0,
                parameterSetPointerOut: nil,
                parameterSetSizeOut: nil,
                parameterSetCountOut: &count,
                nalUnitHeaderLengthOut: &nalLengthHeader
            )
        } else {
            queryStatus = CMVideoFormatDescriptionGetH264ParameterSetAtIndex(
                formatDesc,
                parameterSetIndex: 0,
                parameterSetPointerOut: nil,
                parameterSetSizeOut: nil,
                parameterSetCountOut: &count,
                nalUnitHeaderLengthOut: &nalLengthHeader
            )
        }

        guard queryStatus == noErr, count > 0 else {
            return ([], Int(nalLengthHeader))
        }

        var sets: [Data] = []
        sets.reserveCapacity(count)
        for index in 0..<count {
            var ptr: UnsafePointer<UInt8>?
            var size = 0
            let status: OSStatus
            if codec == .hevc {
                status = CMVideoFormatDescriptionGetHEVCParameterSetAtIndex(
                    formatDesc,
                    parameterSetIndex: index,
                    parameterSetPointerOut: &ptr,
                    parameterSetSizeOut: &size,
                    parameterSetCountOut: nil,
                    nalUnitHeaderLengthOut: nil
                )
            } else {
                status = CMVideoFormatDescriptionGetH264ParameterSetAtIndex(
                    formatDesc,
                    parameterSetIndex: index,
                    parameterSetPointerOut: &ptr,
                    parameterSetSizeOut: &size,
                    parameterSetCountOut: nil,
                    nalUnitHeaderLengthOut: nil
                )
            }
            if status == noErr, let ptr, size > 0 {
                sets.append(Data(bytes: ptr, count: size))
            }
        }
        return (sets, max(1, Int(nalLengthHeader)))
    }

    // MARK: - Audio Capture

    private func handleAudioSampleBuffer(_ sampleBuffer: CMSampleBuffer) {
        lock.lock()
        let stopping = isStopping
        lock.unlock()
        guard !stopping else { return }

        guard let formatDesc = CMSampleBufferGetFormatDescription(sampleBuffer),
              let asbdPtr = CMAudioFormatDescriptionGetStreamBasicDescription(formatDesc) else {
            return
        }
        let asbd = asbdPtr.pointee
        guard (asbd.mFormatFlags & kAudioFormatFlagIsFloat) != 0, asbd.mBitsPerChannel == 32 else {
            return
        }

        var neededSize = 0
        let sizeStatus = CMSampleBufferGetAudioBufferListWithRetainedBlockBuffer(
            sampleBuffer,
            bufferListSizeNeededOut: &neededSize,
            bufferListOut: nil,
            bufferListSize: 0,
            blockBufferAllocator: kCFAllocatorDefault,
            blockBufferMemoryAllocator: kCFAllocatorDefault,
            flags: 0,
            blockBufferOut: nil
        )
        guard sizeStatus == noErr, neededSize > 0 else { return }

        let rawABL = UnsafeMutableRawPointer.allocate(
            byteCount: neededSize,
            alignment: MemoryLayout<AudioBufferList>.alignment
        )
        defer { rawABL.deallocate() }

        let ablPtr = rawABL.assumingMemoryBound(to: AudioBufferList.self)
        var blockBuffer: CMBlockBuffer?
        let status = CMSampleBufferGetAudioBufferListWithRetainedBlockBuffer(
            sampleBuffer,
            bufferListSizeNeededOut: nil,
            bufferListOut: ablPtr,
            bufferListSize: neededSize,
            blockBufferAllocator: kCFAllocatorDefault,
            blockBufferMemoryAllocator: kCFAllocatorDefault,
            flags: kCMSampleBufferFlag_AudioBufferList_Assure16ByteAlignment,
            blockBufferOut: &blockBuffer
        )
        guard status == noErr, let blockBuffer else { return }

        let pcm: Data? = withExtendedLifetime(blockBuffer) {
            let bufferList = UnsafeMutableAudioBufferListPointer(ablPtr)
            let isNonInterleaved = (asbd.mFormatFlags & kAudioFormatFlagIsNonInterleaved) != 0

            if isNonInterleaved {
                var channels: [[Float]] = []
                channels.reserveCapacity(bufferList.count)
                for buffer in bufferList {
                    guard let mData = buffer.mData, buffer.mDataByteSize >= 4 else { continue }
                    let count = Int(buffer.mDataByteSize) / MemoryLayout<Float>.size
                    let typed = mData.assumingMemoryBound(to: Float.self)
                    channels.append(Array(UnsafeBufferPointer(start: typed, count: count)))
                }
                return PCMConverter.float32PlanarToS16LEInterleaved(channels: channels)
            } else if let first = bufferList.first, let mData = first.mData, first.mDataByteSize >= 4 {
                let count = Int(first.mDataByteSize) / MemoryLayout<Float>.size
                let typed = mData.assumingMemoryBound(to: Float.self)
                return PCMConverter.float32InterleavedToS16LE(Array(UnsafeBufferPointer(start: typed, count: count)))
            } else {
                return nil
            }
        }

        guard let pcm, !pcm.isEmpty else { return }

        sendAudio(AudioFrame(
            ptsUs: sampleBufferPTSMicroseconds(sampleBuffer),
            sampleRate: UInt32(max(0, Int(asbd.mSampleRate.rounded()))),
            channels: UInt8(clamping: Int(asbd.mChannelsPerFrame)),
            format: .pcm16LE,
            pcm: pcm
        ))
    }

    /// Samples take 1.5 Mbit/s: too much of a narrow link. AAC takes a tenth and
    /// adds about 50 ms.
    func sendAudio(_ frame: AudioFrame) {
        lock.lock()
        let kbps = bitrateKbps
        lock.unlock()
        guard sendsAAC, kbps < (compressor == nil ? Self.aacBelowKbps : Self.narrowKbps) else {
            compressor = nil
            onAudioFrame?(frame)
            return
        }
        if compressor?.fits(frame) != true { compressor = AudioCompressor(like: frame) }
        guard let compressor else {
            onAudioFrame?(frame)
            return
        }
        for unit in compressor.compress(frame.pcm) {
            onAudioFrame?(AudioFrame(
                ptsUs: frame.ptsUs, sampleRate: frame.sampleRate, channels: frame.channels, format: .aac, pcm: unit
            ))
        }
    }

    private static let aacBelowKbps = 5000

    private func sampleBufferPTSMicroseconds(_ sampleBuffer: CMSampleBuffer) -> UInt64 {
        let pts = CMSampleBufferGetPresentationTimeStamp(sampleBuffer)
        guard CMTIME_IS_NUMERIC(pts) else { return 0 }
        let seconds = CMTimeGetSeconds(pts)
        guard seconds.isFinite, seconds >= 0 else { return 0 }
        return UInt64((seconds * 1_000_000.0).rounded())
    }
}
