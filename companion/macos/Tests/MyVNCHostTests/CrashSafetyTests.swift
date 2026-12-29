// SPDX-License-Identifier: GPL-2.0-or-later

import CoreMedia
import XCTest
@testable import MyVNCHostCore

final class CrashSafetyTests: XCTestCase {
    /// What the guard does with the bytes of a host that then ends.
    private func locks(after bytes: [UInt8], locksAtTry needed: Int = 1, startLocked: Bool = false) throws -> Int {
        let pipe = Pipe()
        try pipe.fileHandleForWriting.write(contentsOf: Data(bytes))
        try pipe.fileHandleForWriting.close()
        var asked = 0
        CurtainGuard.watch(
            pipe.fileHandleForReading, lock: { asked += 1 },
            isLocked: { startLocked || asked >= needed }, interval: 0.001
        )
        return asked
    }

    func testGuardLocksOnlyWhenTheCurtainWasUp() throws {
        XCTAssertEqual(try locks(after: [CurtainGuard.up]), 1)
        XCTAssertEqual(try locks(after: [CurtainGuard.up, CurtainGuard.down]), 0)
        XCTAssertEqual(try locks(after: [CurtainGuard.up, CurtainGuard.down, CurtainGuard.up]), 1)
        XCTAssertEqual(try locks(after: []), 0)
        XCTAssertEqual(try locks(after: [CurtainGuard.up], startLocked: true), 0)
        XCTAssertEqual(try locks(after: [CurtainGuard.up], locksAtTry: 3), 3)
    }

    func testCurtainTellsItsGuard() throws {
        let out = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: out) }
        var guardian: CurtainGuard? = CurtainGuard(
            executable: URL(fileURLWithPath: "/bin/sh"), arguments: ["-c", "cat > '\(out.path)'"]
        )
        let backend = MockCurtainBackend(displays: [CurtainDisplayDescriptor(
            displayID: 10, frame: CGRect(x: 0, y: 0, width: 1440, height: 900), isVirtual: false
        )])
        var curtain: CurtainManager? = CurtainManager(
            backend: backend, lockScreenHandler: { true }, isScreenLocked: { false }, guardian: guardian
        )
        curtain?.activate()
        curtain?.refresh() // says nothing new
        backend.displays = []
        curtain?.refresh()
        curtain?.deactivate()
        curtain = nil
        guardian = nil // ends the pipe
        let want = Data([CurtainGuard.up, CurtainGuard.down])
        for _ in 0..<100 where (try? Data(contentsOf: out)) != want { Thread.sleep(forTimeInterval: 0.05) }
        XCTAssertEqual(try Data(contentsOf: out), want)
    }

    func testMovedWindowsSurviveOnDiskWithoutTheirTitles() throws {
        let dir = FileManager.default.temporaryDirectory.appendingPathComponent(UUID().uuidString)
        defer { try? FileManager.default.removeItem(at: dir) }
        let store = WindowStore(url: dir.appendingPathComponent("moved.json"))
        XCTAssertTrue(store.load().isEmpty)
        let key = WindowKey(pid: 7, launched: Date(timeIntervalSince1970: 1_700_000_000.123), title: "Secret plan", index: 2)
        let frames = [key: SavedWindowFrame(origin: CGPoint(x: -10.5, y: 20), size: CGSize(width: 300, height: 200))]
        store.save(frames)
        XCTAssertEqual(store.load(), frames)
        XCTAssertFalse(String(decoding: try Data(contentsOf: store.url), as: UTF8.self).contains("Secret"))
        let mode = try FileManager.default.attributesOfItem(atPath: store.url.path)[.posixPermissions] as? Int
        XCTAssertEqual(mode, 0o600)
        store.save([:])
        XCTAssertFalse(FileManager.default.fileExists(atPath: store.url.path))
    }

    /// Pictures come faster than the encoder answers: only the newest waits.
    func testEncoderHoldsAtMostTwoPictures() throws {
        let encoder = ScreenCaptureEncoder(codec: .hevc, width: 3840, height: 2160, fps: 60, captureAudio: false)
        let lock = NSLock()
        var stamps: [UInt64] = []
        encoder.onVideoFrame = { frame in lock.withLock { stamps.append(frame.ptsUs) } }
        try encoder.startWithoutCapture()
        var most = 0
        for i in 0..<120 {
            encoder.feed(try sample(at: i))
            most = max(most, encoder.picturesInEncoder)
            Thread.sleep(forTimeInterval: 0.002)
        }
        Thread.sleep(forTimeInterval: 1)
        XCTAssertLessThanOrEqual(most, 2)
        lock.withLock {
            XCTAssertLessThan(stamps.count, 120)
            XCTAssertEqual(stamps.last, 119_000, "the newest picture must arrive")
            XCTAssertEqual(stamps, stamps.sorted())
        }
    }

    private func sample(at ms: Int) throws -> CMSampleBuffer {
        var buffer: CVPixelBuffer?
        CVPixelBufferCreate(nil, 3840, 2160, kCVPixelFormatType_420YpCbCr8BiPlanarFullRange,
                            [kCVPixelBufferIOSurfacePropertiesKey: [:]] as CFDictionary, &buffer)
        let image = try XCTUnwrap(buffer)
        var format: CMVideoFormatDescription?
        CMVideoFormatDescriptionCreateForImageBuffer(allocator: nil, imageBuffer: image, formatDescriptionOut: &format)
        var timing = CMSampleTimingInfo(
            duration: .invalid, presentationTimeStamp: CMTime(value: CMTimeValue(ms), timescale: 1000), decodeTimeStamp: .invalid
        )
        var out: CMSampleBuffer?
        CMSampleBufferCreateReadyWithImageBuffer(
            allocator: nil, imageBuffer: image, formatDescription: try XCTUnwrap(format), sampleTiming: &timing, sampleBufferOut: &out
        )
        return try XCTUnwrap(out)
    }
}
