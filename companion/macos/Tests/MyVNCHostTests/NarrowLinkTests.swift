// SPDX-License-Identifier: GPL-2.0-or-later

import CoreMedia
import CoreText
import XCTest
@testable import MyVNCHostCore

final class NarrowLinkTests: XCTestCase {
    private func tone(_ frames: Int, from start: Int) -> AudioFrame {
        var pcm = Data()
        for i in start..<(start + frames) {
            let v = Int16(16_384 * sin(2 * .pi * 1000 * Double(i) / 48_000)).littleEndian
            for _ in 0..<2 { withUnsafeBytes(of: v) { pcm.append(contentsOf: $0) } }
        }
        return AudioFrame(ptsUs: UInt64(start), sampleRate: 48_000, channels: 2, format: .pcm16LE, pcm: pcm)
    }

    func testSoundIsCompressedOnlyOnANarrowLink() {
        let encoder = ScreenCaptureEncoder(codec: .hevc, width: 1280, height: 720, fps: 60, bitrateKbps: 12_000)
        encoder.sendsAAC = true
        var sent: [AudioFrame] = []
        encoder.onAudioFrame = { sent.append($0) }
        func second() -> (formats: Set<UInt8>, bytes: Int, count: Int) {
            sent = []
            for i in 0..<50 { encoder.sendAudio(tone(960, from: i * 960)) }
            return (Set(sent.map(\.format.rawValue)), sent.reduce(0) { $0 + $1.pcm.count }, sent.count)
        }
        XCTAssertEqual(second().formats, [AudioFormat.pcm16LE.rawValue])
        encoder.updateBitrate(kbps: 3000)
        let narrow = second()
        XCTAssertEqual(narrow.formats, [AudioFormat.aac.rawValue])
        XCTAssertGreaterThan(narrow.count, 40)
        XCTAssertLessThan(narrow.bytes, 24_000)
        encoder.updateBitrate(kbps: 7000) // not back at once
        XCTAssertEqual(second().formats, [AudioFormat.aac.rawValue])
        encoder.updateBitrate(kbps: 9000)
        XCTAssertEqual(second().formats, [AudioFormat.pcm16LE.rawValue])
        encoder.sendsAAC = false
        encoder.updateBitrate(kbps: 1000)
        XCTAssertEqual(second().formats, [AudioFormat.pcm16LE.rawValue])
    }

    func testKeyframesAreSmallOnANarrowLink() throws {
        func keyframes(_ kbps: Int) throws -> [Int] {
            let encoder = ScreenCaptureEncoder(codec: .hevc, width: 1920, height: 1080, fps: 60, bitrateKbps: kbps)
            let lock = NSLock()
            var keys: [Int] = []
            encoder.onVideoFrame = { frame in
                guard frame.videoFlags & VideoFrame.flagKeyframe != 0 else { return }
                lock.lock()
                keys.append(frame.bitstream.count)
                lock.unlock()
            }
            try encoder.startWithoutCapture()
            for tick in 0..<120 {
                if tick == 60 { encoder.forceKeyframe() }
                if let sample = Self.page(tick) { encoder.feed(sample) }
                Thread.sleep(forTimeInterval: 1.0 / 60)
            }
            Thread.sleep(forTimeInterval: 0.3)
            lock.lock()
            defer { lock.unlock() }
            return keys
        }
        let wide = try keyframes(12_000), narrow = try keyframes(2000)
        XCTAssertEqual(wide.count, 2)
        XCTAssertEqual(narrow.count, 2)
        print("keyframes wide \(wide) narrow \(narrow)")
        // Dense text to the edges, the worst case; a desktop gains more.
        XCTAssertLessThan(narrow[0] * 10, wide[0] * 8)
        XCTAssertLessThan(narrow[1] * 10, wide[1] * 7)
    }

    /// A page of small text that scrolls.
    private static let pages = (0..<8).compactMap { drawPage($0) }

    static func drawPage(_ tick: Int) -> CVPixelBuffer? {
        var buffer: CVPixelBuffer?
        CVPixelBufferCreate(nil, 1920, 1080, kCVPixelFormatType_32BGRA,
                            [kCVPixelBufferIOSurfacePropertiesKey: [:]] as CFDictionary, &buffer)
        guard let buffer else { return nil }
        CVPixelBufferLockBaseAddress(buffer, [])
        defer { CVPixelBufferUnlockBaseAddress(buffer, []) }
        guard let context = CGContext(
            data: CVPixelBufferGetBaseAddress(buffer), width: 1920, height: 1080, bitsPerComponent: 8,
            bytesPerRow: CVPixelBufferGetBytesPerRow(buffer), space: CGColorSpaceCreateDeviceRGB(),
            bitmapInfo: CGImageAlphaInfo.premultipliedFirst.rawValue | CGBitmapInfo.byteOrder32Little.rawValue
        ) else { return nil }
        context.setFillColor(CGColor(gray: 0.98, alpha: 1))
        context.fill(CGRect(x: 0, y: 0, width: 1920, height: 1080))
        let font = CTFontCreateWithName("Menlo" as CFString, 13, nil)
        for row in -1..<72 {
            var seed = UInt32(truncatingIfNeeded: 1000 + row - tick * 3 / 15) &* 2_654_435_761
            let text = String((0..<230).map { _ -> Character in
                seed = seed &* 1_664_525 &+ 1_013_904_223
                return Character(UnicodeScalar(UInt8(33 + (seed >> 24) % 90)))
            })
            let line = CTLineCreateWithAttributedString(NSAttributedString(
                string: text, attributes: [NSAttributedString.Key(kCTFontAttributeName as String): font]
            ))
            context.textPosition = CGPoint(x: 8, y: Double(row * 15 + tick * 3 % 15))
            CTLineDraw(line, context)
        }
        return buffer
    }

    private static func page(_ tick: Int) -> CMSampleBuffer? { SyntheticHostTests.sample(pages[tick % pages.count]) }
}
