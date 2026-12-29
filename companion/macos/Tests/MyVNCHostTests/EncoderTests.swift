// SPDX-License-Identifier: GPL-2.0-or-later

import CoreMedia
import CoreVideo
import Foundation
import VideoToolbox
import XCTest
@testable import MyVNCHostCore

final class EncoderTests: XCTestCase {
    // MARK: - EncoderRecovery

    func testSilenceRestartsThenFallsBackThenProbes() {
        var recovery = EncoderRecovery()
        recovery.submitted(at: 0)
        XCTAssertFalse(recovery.needsRestart(at: 1.9))
        XCTAssertTrue(recovery.needsRestart(at: 2))
        XCTAssertEqual(recovery.restart(at: 2), .hardware)
        XCTAssertFalse(recovery.answered(epoch: 1, at: 2.1), "an answer of the old session")

        recovery.submitted(at: 2)
        XCTAssertTrue(recovery.needsRestart(at: 4))
        XCTAssertEqual(recovery.restart(at: 4), .software)
        recovery.submitted(at: 4)
        XCTAssertTrue(recovery.answered(epoch: 3, at: 4.1))
        XCTAssertFalse(recovery.needsRestart(at: 33))
        XCTAssertTrue(recovery.needsRestart(at: 34))
        XCTAssertEqual(recovery.restart(at: 34), .hardware)

        // Still broken: software again, and the next probe comes later.
        recovery.submitted(at: 34)
        XCTAssertEqual(recovery.restart(at: 36), .software)
        XCTAssertFalse(recovery.needsRestart(at: 95))
        XCTAssertTrue(recovery.needsRestart(at: 96))
    }

    func testAStallMuchLaterTriesTheHardwareAgain() {
        var recovery = EncoderRecovery()
        XCTAssertEqual(recovery.restart(at: 0), .hardware)
        recovery.submitted(at: 100)
        XCTAssertEqual(recovery.restart(at: 102), .hardware)
    }

    func testRefusedPicturesLeadToARestart() {
        var recovery = EncoderRecovery()
        for i in 0..<60 {
            recovery.submitted(at: Double(i) / 60)
            recovery.failed(at: Double(i) / 60)
        }
        XCTAssertTrue(recovery.needsRestart(at: 1))
    }

    func testRefinerSpendsByChange() {
        var refiner = StillRefiner()
        refiner.changed(share: 0.0001)
        XCTAssertEqual(refiner.left, 1)
        refiner.changed(share: 1)
        XCTAssertEqual(refiner.left, StillRefiner.passes)
        refiner.passDone()
        refiner.changed(share: 0.0001)
        XCTAssertEqual(refiner.left, StillRefiner.passes)
    }

    // MARK: - With VideoToolbox

    func testStillPictureGetsSharperWithoutKeyframes() throws {
        let run = try Run(chroma: .yuv444)
        for tick in 0..<30 { run.feed(tick) }
        run.wait { $0.count >= 30 }
        let moving = run.frames
        run.encoder.refineStill()
        run.wait { $0.count >= 30 + StillRefiner.passes }
        Thread.sleep(forTimeInterval: 0.3)
        let frames = run.frames
        XCTAssertEqual(frames.count, 30 + StillRefiner.passes)
        XCTAssertEqual(frames.filter { $0.videoFlags & VideoFrame.flagKeyframe != 0 }.count, 1)
        XCTAssertTrue(frames.allSatisfy { $0.chroma == .yuv444 })
        XCTAssertTrue(zip(frames, frames.dropFirst()).allSatisfy { $0.ptsUs < $1.ptsUs })
        let before = try run.quality(upTo: moving.count), after = try run.quality(upTo: frames.count)
        print("still picture: \(before) dB, refined \(after) dB")
        XCTAssertGreaterThan(after, before + 0.5)
        run.stop()
    }

    func testChangeEndsTheRefinement() throws {
        let run = try Run(chroma: .yuv420)
        run.feed(0)
        run.encoder.refineStill()
        run.wait { $0.count >= 3 }
        run.feed(1)
        Thread.sleep(forTimeInterval: 0.2)
        let count = run.frames.count
        Thread.sleep(forTimeInterval: 0.5)
        XCTAssertEqual(run.frames.count, count)
        run.stop()
    }

    func testKeyframeOnAStillScreen() throws {
        let run = try Run(chroma: .yuv420)
        run.feed(0)
        run.wait { $0.count == 1 }
        run.encoder.forceKeyframe()
        run.wait { $0.count == 2 }
        XCTAssertEqual(run.frames.last.map { $0.videoFlags & VideoFrame.flagKeyframe }, VideoFrame.flagKeyframe)
        run.stop()
    }

    func testSilentHardwareEncoderIsReplaced() throws {
        let run = try Run(chroma: .yuv444)
        run.feed(0)
        run.wait { $0.count == 1 }
        run.encoder.losesOutput = { $0 == .hardware }
        run.feed(1)
        run.wait(8) { $0.count >= 2 }
        let frame = try XCTUnwrap(run.frames.last)
        XCTAssertEqual(run.frames.count, 2)
        XCTAssertEqual(frame.chroma, .yuv420, "from the software encoder")
        XCTAssertNotEqual(frame.videoFlags & VideoFrame.flagKeyframe, 0)
        run.feed(2)
        run.wait { $0.count >= 3 }
        XCTAssertEqual(run.logs.count, 2, "\(run.logs)")
        run.stop()
    }

    /// An encoder without a screen, and what it sent.
    private final class Run {
        let encoder: ScreenCaptureEncoder
        private let lock = NSLock()
        private var _frames: [VideoFrame] = []
        private var _logs: [String] = []
        private var last = 0

        var frames: [VideoFrame] { lock.withLock { _frames } }
        var logs: [String] { lock.withLock { _logs } }

        init(chroma: VideoChroma) throws {
            encoder = ScreenCaptureEncoder(codec: .hevc, chroma: chroma, width: 1280, height: 720, fps: 60, bitrateKbps: 6000)
            encoder.onVideoFrame = { [weak self] frame in self?.lock.withLock { self?._frames.append(frame) } }
            encoder.onLog = { [weak self] line in self?.lock.withLock { self?._logs.append(line) } }
            try encoder.startWithoutCapture()
        }

        func feed(_ tick: Int) {
            last = tick
            encoder.feed(Self.sample(Self.picture(tick)))
            Thread.sleep(forTimeInterval: 1.0 / 60)
        }

        func wait(_ seconds: Double = 5, _ done: ([VideoFrame]) -> Bool) {
            let end = Date().addingTimeInterval(seconds)
            while !done(frames), Date() < end { Thread.sleep(forTimeInterval: 0.01) }
            XCTAssertTrue(done(frames), "\(frames.count) frames, log \(logs)")
        }

        func stop() {
            let stopped = DispatchSemaphore(value: 0)
            Task { [encoder] in await encoder.stop(); stopped.signal() }
            stopped.wait()
        }

        /// PSNR of picture `count` against the last one fed.
        func quality(upTo count: Int) throws -> Double {
            var format: CMFormatDescription?
            var session: VTDecompressionSession?
            var output: CVImageBuffer?
            for frame in frames.prefix(count) {
                var units: [Data] = [], start = 0
                let bytes = [UInt8](frame.bitstream)
                var i = 0
                while i + 4 <= bytes.count {
                    if bytes[i] == 0, bytes[i + 1] == 0, bytes[i + 2] == 0, bytes[i + 3] == 1 {
                        if i > start { units.append(Data(bytes[start..<i])) }
                        start = i + 4
                        i += 4
                    } else {
                        i += 1
                    }
                }
                units.append(Data(bytes[start...]))
                let sets = units.filter { (32...34).contains(($0[$0.startIndex] >> 1) & 0x3F) }.map { [UInt8]($0) }
                if session == nil {
                    let pointers = sets.map { set -> UnsafePointer<UInt8> in
                        let copy = UnsafeMutablePointer<UInt8>.allocate(capacity: set.count)
                        copy.initialize(from: set, count: set.count)
                        return UnsafePointer(copy)
                    }
                    defer { pointers.forEach { $0.deallocate() } }
                    CMVideoFormatDescriptionCreateFromHEVCParameterSets(
                        allocator: nil, parameterSetCount: sets.count, parameterSetPointers: pointers,
                        parameterSetSizes: sets.map(\.count), nalUnitHeaderLength: 4, extensions: nil, formatDescriptionOut: &format
                    )
                    VTDecompressionSessionCreate(
                        allocator: nil, formatDescription: try XCTUnwrap(format), decoderSpecification: nil,
                        imageBufferAttributes: [kCVPixelBufferPixelFormatTypeKey: kCVPixelFormatType_32BGRA] as CFDictionary,
                        outputCallback: nil, decompressionSessionOut: &session
                    )
                }
                var payload = Data()
                for unit in units where !(32...34).contains((unit[unit.startIndex] >> 1) & 0x3F) {
                    withUnsafeBytes(of: UInt32(unit.count).bigEndian) { payload.append(contentsOf: $0) }
                    payload.append(unit)
                }
                var block: CMBlockBuffer?
                CMBlockBufferCreateWithMemoryBlock(
                    allocator: nil, memoryBlock: nil, blockLength: payload.count, blockAllocator: nil, customBlockSource: nil,
                    offsetToData: 0, dataLength: payload.count, flags: kCMBlockBufferAssureMemoryNowFlag, blockBufferOut: &block
                )
                _ = payload.withUnsafeBytes {
                    CMBlockBufferReplaceDataBytes(with: $0.baseAddress!, blockBuffer: block!, offsetIntoDestination: 0, dataLength: payload.count)
                }
                var sample: CMSampleBuffer?
                var size = payload.count
                CMSampleBufferCreateReady(
                    allocator: nil, dataBuffer: block, formatDescription: format, sampleCount: 1, sampleTimingEntryCount: 0,
                    sampleTimingArray: nil, sampleSizeEntryCount: 1, sampleSizeArray: &size, sampleBufferOut: &sample
                )
                VTDecompressionSessionDecodeFrame(
                    try XCTUnwrap(session), sampleBuffer: try XCTUnwrap(sample), flags: [], infoFlagsOut: nil
                ) { _, _, image, _, _ in output = image }
            }
            return Self.psnr(try XCTUnwrap(output), Self.picture(last))
        }

        private static func psnr(_ a: CVPixelBuffer, _ b: CVPixelBuffer) -> Double {
            CVPixelBufferLockBaseAddress(a, .readOnly)
            CVPixelBufferLockBaseAddress(b, .readOnly)
            defer {
                CVPixelBufferUnlockBaseAddress(a, .readOnly)
                CVPixelBufferUnlockBaseAddress(b, .readOnly)
            }
            let pa = CVPixelBufferGetBaseAddress(a)!.assumingMemoryBound(to: UInt8.self)
            let pb = CVPixelBufferGetBaseAddress(b)!.assumingMemoryBound(to: UInt8.self)
            let (ra, rb) = (CVPixelBufferGetBytesPerRow(a), CVPixelBufferGetBytesPerRow(b))
            var sum = 0
            for y in 0..<720 {
                for x in 0..<(1280 * 4) where x & 3 != 3 {
                    let d = Int(pa[y * ra + x]) - Int(pb[y * rb + x])
                    sum += d * d
                }
            }
            return 10 * log10(255 * 255 * Double(1280 * 720 * 3) / Double(max(sum, 1)))
        }

        /// Colored stripes one pixel wide, as thin text is, over a moving gradient.
        private static func picture(_ tick: Int) -> CVPixelBuffer {
            var buffer: CVPixelBuffer?
            CVPixelBufferCreate(nil, 1280, 720, kCVPixelFormatType_32BGRA,
                                [kCVPixelBufferIOSurfacePropertiesKey: [:]] as CFDictionary, &buffer)
            let picture = buffer!
            CVPixelBufferLockBaseAddress(picture, [])
            let base = CVPixelBufferGetBaseAddress(picture)!.assumingMemoryBound(to: UInt8.self)
            let stride = CVPixelBufferGetBytesPerRow(picture)
            for y in 0..<720 {
                for x in 0..<1280 {
                    let mark = ((x + tick * 4) &* 7919 ^ (y / 12) &* 104_729) & 7 == 0
                    let p = base + y * stride + x * 4
                    p[0] = mark ? 40 : UInt8(x * 200 / 1280)
                    p[1] = mark ? 60 : UInt8(y * 200 / 720)
                    p[2] = mark ? 230 : 90
                    p[3] = 255
                }
            }
            CVPixelBufferUnlockBaseAddress(picture, [])
            return picture
        }

        private static func sample(_ buffer: CVPixelBuffer) -> CMSampleBuffer {
            var format: CMVideoFormatDescription?
            CMVideoFormatDescriptionCreateForImageBuffer(allocator: nil, imageBuffer: buffer, formatDescriptionOut: &format)
            var timing = CMSampleTimingInfo(
                duration: .invalid,
                presentationTimeStamp: CMClockGetTime(CMClockGetHostTimeClock()),
                decodeTimeStamp: .invalid
            )
            var sample: CMSampleBuffer?
            CMSampleBufferCreateReadyWithImageBuffer(
                allocator: nil, imageBuffer: buffer, formatDescription: format!, sampleTiming: &timing, sampleBufferOut: &sample
            )
            return sample!
        }
    }
}
