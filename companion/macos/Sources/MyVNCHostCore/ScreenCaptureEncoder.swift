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
    private var crispBitrateRestorePending = false
    private var captureAudio: Bool
    private let showsCursor: Bool
    private var activeDisplayID: CGDirectDisplayID = 0
    private var _excludedWindowIDs: Set<CGWindowID> = []
    private var forceNextKeyframe = false
    private var isStopping = false
    private var generation: UInt64 = 0
    private var sessionGeneration: UInt64 = 0

    public var onVideoFrame: ((VideoFrame) -> Void)?
    public var onAudioFrame: ((AudioFrame) -> Void)?
    public var onStreamError: ((Error) -> Void)?
    public var onFrameActivity: ((Bool) -> Void)?
    /// Whether the connection can take another picture; nil for always. True
    /// means that the picture is encoded. Set before `start`, called on the
    /// capture queue.
    public var admitsPicture: (() -> Bool)?

    // Capture queue only.
    private var hold = PictureHold<CMSampleBuffer>()
    private var budget = PictureBudget()
    private var holdPollScheduled = false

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
        width: Int,
        height: Int,
        fps: Int,
        bitrateKbps: Int = 12_000,
        captureAudio: Bool = true,
        showsCursor: Bool = true
    ) {
        self.codec = codec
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
        let streamConfig = makeStreamConfiguration(
            width: currentConfig.width,
            height: currentConfig.height,
            fps: currentConfig.fps,
            captureAudio: currentConfig.captureAudio
        )

        let newSession = try Self.createCompressionSession(
            owner: self,
            codec: currentConfig.codec,
            width: currentConfig.width,
            height: currentConfig.height,
            fps: currentConfig.fps,
            bitrateKbps: currentConfig.bitrateKbps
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
        crispBitrateRestorePending = false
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

    public func requestCrispKeyframe(bitrateMultiplier: Double = 1.5) {
        let safeMultiplier = max(1.0, bitrateMultiplier)
        captureQueue.async { [weak self] in
            guard let self else { return }
            self.lock.lock()
            guard !self.isStopping else {
                self.lock.unlock()
                return
            }
            let base = self.scaledBitrateLocked
            let boosted = min(max(Int((Double(base) * safeMultiplier).rounded()), 500), self.maxBitrateKbps)
            self.forceNextKeyframe = true
            let session = self.compressionSession
            if boosted > base {
                self.crispBitrateRestorePending = true
            }
            self.lock.unlock()

            if let session, boosted > base {
                VTSessionSetProperty(
                    session,
                    key: kVTCompressionPropertyKey_AverageBitRate,
                    value: NSNumber(value: boosted * 1000)
                )
            }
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
            self.forceNextKeyframe = true
            self.lock.unlock()
        }
    }

    public func updateBitrate(kbps: Int) {
        let clamped = min(max(500, kbps), maxBitrateKbps)
        lock.lock()
        bitrateKbps = clamped
        crispBitrateRestorePending = false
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

    /// The bitrate after `budget`. Capture queue only, with the lock held.
    private var scaledBitrateLocked: Int {
        max(500, Int(Double(bitrateKbps) * budget.scale))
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
        streamConfig.pixelFormat = kCVPixelFormatType_420YpCbCr8BiPlanarFullRange
        streamConfig.showsCursor = showsCursor
        // Three pictures in the encoder, one held by the gate, two to capture into:
        // without a free one, the last picture before the screen stops is lost.
        streamConfig.queueDepth = 6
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
        budget.pictureCaptured()
        if budget.update() {
            lock.lock()
            let kbps = bitrateKbps
            lock.unlock()
            updateBitrate(kbps: kbps)
        }
        if let ready = hold.offer(sampleBuffer, open: admitsPicture?() ?? true) {
            budget.pictureAdmitted()
            encodeVideoSampleBuffer(ready)
        } else {
            scheduleHoldPoll()
        }
    }

    // MARK: - Synthetic input (tests)

    /// Starts the encoder without a capture stream; `feed` supplies pictures.
    func startWithoutCapture() throws {
        lock.lock()
        let config = (codec, width, height, fps, bitrateKbps)
        lock.unlock()
        let session = try Self.createCompressionSession(
            owner: self, codec: config.0, width: config.1, height: config.2, fps: config.3, bitrateKbps: config.4
        )
        lock.lock()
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
            guard self.hold.held != nil else { return }
            if let ready = self.hold.poll(open: self.admitsPicture?() ?? true) {
                self.budget.pictureAdmitted()
                self.encodeVideoSampleBuffer(ready)
            } else {
                self.scheduleHoldPoll()
            }
        }
    }

    private func sampleBufferHasScreenActivity(_ sampleBuffer: CMSampleBuffer) -> Bool {
        if let attachments = CMSampleBufferGetSampleAttachmentsArray(sampleBuffer, createIfNecessary: false) as? [[SCStreamFrameInfo: Any]],
           let first = attachments.first,
           let statusRaw = first[.status] as? Int,
           let status = SCFrameStatus(rawValue: statusRaw) {
            return status == .complete
        }
        return CMSampleBufferGetImageBuffer(sampleBuffer) != nil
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
        width: Int,
        height: Int,
        fps: Int,
        bitrateKbps: Int
    ) throws -> VTCompressionSession {
        let codecType: CMVideoCodecType = (codec == .hevc) ? kCMVideoCodecType_HEVC : kCMVideoCodecType_H264
        let encoderSpec: [String: Any] = [
            kVTVideoEncoderSpecification_EnableHardwareAcceleratedVideoEncoder as String: true,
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
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_MaxKeyFrameInterval, value: NSNumber(value: fps * 2))
        let profile = (codec == .hevc) ? kVTProfileLevel_HEVC_Main_AutoLevel : kVTProfileLevel_H264_High_AutoLevel
        VTSessionSetProperty(session, key: kVTCompressionPropertyKey_ProfileLevel, value: profile)

        VTCompressionSessionPrepareToEncodeFrames(session)
        return session
    }

    private static func finishAndInvalidate(session: VTCompressionSession) {
        VTCompressionSessionCompleteFrames(session, untilPresentationTimeStamp: .invalid)
        VTCompressionSessionInvalidate(session)
    }

    private func encodeVideoSampleBuffer(_ sampleBuffer: CMSampleBuffer) {
        guard let imageBuffer = CMSampleBufferGetImageBuffer(sampleBuffer) else { return }

        lock.lock()
        guard let session = compressionSession, !isStopping else {
            lock.unlock()
            return
        }
        let wantKeyframe = forceNextKeyframe
        forceNextKeyframe = false
        let restoreBitrateAfterEncode = wantKeyframe && crispBitrateRestorePending
        if restoreBitrateAfterEncode {
            crispBitrateRestorePending = false
        }
        let normalBitrateKbps = scaledBitrateLocked
        lock.unlock()

        let pts = CMSampleBufferGetPresentationTimeStamp(sampleBuffer)
        let duration = CMSampleBufferGetDuration(sampleBuffer)
        var frameProps: CFDictionary?
        if wantKeyframe {
            frameProps = [kVTEncodeFrameOptionKey_ForceKeyFrame as String: true] as CFDictionary
        }

        VTCompressionSessionEncodeFrame(
            session,
            imageBuffer: imageBuffer,
            presentationTimeStamp: pts,
            duration: duration,
            frameProperties: frameProps,
            sourceFrameRefcon: nil,
            infoFlagsOut: nil
        )

        if restoreBitrateAfterEncode {
            VTSessionSetProperty(
                session,
                key: kVTCompressionPropertyKey_AverageBitRate,
                value: NSNumber(value: normalBitrateKbps * 1000)
            )
        }
    }

    private static let vtOutputCallback: VTCompressionOutputCallback = { refcon, _, status, _, sampleBuffer in
        guard status == noErr, let refcon, let sampleBuffer else { return }
        let encoder = Unmanaged<ScreenCaptureEncoder>.fromOpaque(refcon).takeUnretainedValue()
        encoder.handleEncodedSampleBuffer(sampleBuffer)
    }

    private func handleEncodedSampleBuffer(_ sampleBuffer: CMSampleBuffer) {
        lock.lock()
        let stopping = isStopping
        let currentCodec = codec
        lock.unlock()
        guard !stopping else { return }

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
            chroma: .yuv420,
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

        let frame = AudioFrame(
            ptsUs: sampleBufferPTSMicroseconds(sampleBuffer),
            sampleRate: UInt32(max(0, Int(asbd.mSampleRate.rounded()))),
            channels: UInt8(clamping: Int(asbd.mChannelsPerFrame)),
            format: .pcm16LE,
            pcm: pcm
        )
        onAudioFrame?(frame)
    }

    private func sampleBufferPTSMicroseconds(_ sampleBuffer: CMSampleBuffer) -> UInt64 {
        let pts = CMSampleBufferGetPresentationTimeStamp(sampleBuffer)
        guard CMTIME_IS_NUMERIC(pts) else { return 0 }
        let seconds = CMTimeGetSeconds(pts)
        guard seconds.isFinite, seconds >= 0 else { return 0 }
        return UInt64((seconds * 1_000_000.0).rounded())
    }
}
