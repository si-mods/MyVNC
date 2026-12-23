import CoreMedia
import CoreVideo
import XCTest
@testable import MyVNCHostCore

/// A host with synthetic pictures instead of screen capture, for tests of the
/// whole path against the Go client (viewer/synthetic_host_test.go). It needs
/// no Screen Recording permission. Opt-in: MYVNC_TEST_SYNTHETIC_HOST is the
/// number of seconds to serve, MYVNC_TEST_PORT the port. With
/// MYVNC_TEST_NO_GATE=1 the host sends without a limit. MYVNC_TEST_UDP_LOSS is
/// the share of datagrams to lose in percent, MYVNC_TEST_UDP_KBPS a rate above
/// which they are lost, and MYVNC_TEST_UDP_DEAD=5-9 the seconds of a session in
/// which all are. MYVNC_TEST_STILL=1 refines the picture in each pause.
/// MYVNC_TEST_TEXT=1 scrolls a page of text up and down.
final class SyntheticHostTests: XCTestCase {
    func testServeSyntheticHost() throws {
        let env = ProcessInfo.processInfo.environment
        guard let seconds = env["MYVNC_TEST_SYNTHETIC_HOST"].flatMap(Double.init),
              let port = env["MYVNC_TEST_PORT"].flatMap(UInt16.init) else {
            throw XCTSkip("set MYVNC_TEST_SYNTHETIC_HOST and MYVNC_TEST_PORT to serve synthetic pictures")
        }
        let server = try CompanionServer(config: CompanionConfig(
            port: port,
            token: "synthetic",
            enableVirtualDisplay: false,
            enableAudio: false,
            enableBonjour: false,
            enableCurtain: false,
            lockOnDisconnect: false,
            enableLidAwake: false,
            enableAdaptiveFPS: false
        ))
        server.screenLockedProvider = { false }
        server.enableCapturePipeline = false
        let loss = env["MYVNC_TEST_UDP_LOSS"].flatMap(Double.init) ?? 0
        let kbps = env["MYVNC_TEST_UDP_KBPS"].flatMap(Double.init) ?? 0
        let dead = (env["MYVNC_TEST_UDP_DEAD"] ?? "").split(separator: "-").compactMap { Double($0) }
        var begin: TimeInterval?, bucket = 40_000.0, last: TimeInterval = 0
        server.losesDatagram = {
            let now = SendGate.now()
            let second = now - (begin ?? now)
            begin = begin ?? now
            if dead.count == 2, second >= dead[0], second < dead[1] { return true }
            if kbps > 0 {
                bucket = min(40_000, bucket + (now - last) * kbps * 125)
                last = now
                if bucket < 1200 { return true }
                bucket -= 1200
            }
            return Double.random(in: 0..<100) < loss
        }
        defer { server.stop() }

        let text = env["MYVNC_TEST_TEXT"] == "1"
        let pictures = (0..<60).compactMap { text ? NarrowLinkTests.drawPage($0) : Self.picture(tick: $0) }
        XCTAssertEqual(pictures.count, 60)
        try server.start()

        var encoder: ScreenCaptureEncoder?
        var tick = 0, moved = 0
        let end = Date().addingTimeInterval(seconds)
        while Date() < end {
            Thread.sleep(forTimeInterval: 1.0 / 60)
            guard let active = server.activeEncoder else { continue }
            if active !== encoder {
                encoder = active
                if env["MYVNC_TEST_NO_GATE"] == "1" { active.admitsPicture = nil }
                try active.startWithoutCapture()
            }
            tick += 1
            if env["MYVNC_TEST_STILL"] == "1", tick % 370 == 331 { active.refineStill() }
            // Motion for five seconds, then a pause of one: still pictures are not
            // captured. It goes on where it stopped, away from the jump at the end
            // of the pictures.
            if tick % 370 < 310, let sample = Self.sample(pictures[text ? 59 - abs(59 - moved % 118) : moved % 60]) {
                moved += 1
                active.feed(sample)
            }
        }
    }

    /// Moving blocks with a faint texture: enough detail for any bitrate, and
    /// still compressible to a low one, as pure noise is not.
    private static func picture(tick: Int) -> CVPixelBuffer? {
        var buffer: CVPixelBuffer?
        CVPixelBufferCreate(nil, 1280, 720, kCVPixelFormatType_420YpCbCr8BiPlanarFullRange,
                            [kCVPixelBufferIOSurfacePropertiesKey: [:]] as CFDictionary, &buffer)
        guard let buffer else { return nil }
        CVPixelBufferLockBaseAddress(buffer, [])
        for plane in 0..<2 {
            let base = CVPixelBufferGetBaseAddressOfPlane(buffer, plane)!.assumingMemoryBound(to: UInt8.self)
            let stride = CVPixelBufferGetBytesPerRowOfPlane(buffer, plane)
            for y in 0..<CVPixelBufferGetHeightOfPlane(buffer, plane) {
                for x in 0..<stride {
                    let block = UInt32(truncatingIfNeeded: ((x + tick * 8) / 64) &* 73_856_093 ^ (y / 64) &* 19_349_663)
                    let grain = UInt32(truncatingIfNeeded: (x &* 7_919 ^ y &* 104_729 ^ tick &* 1_299_709) &* 2_654_435_761)
                    base[y * stride + x] = plane == 0 ? UInt8(64 + (block >> 9) & 0x7F + (grain >> 27)) : 128
                }
            }
        }
        CVPixelBufferUnlockBaseAddress(buffer, [])
        return buffer
    }

    static func sample(_ buffer: CVPixelBuffer) -> CMSampleBuffer? {
        var format: CMVideoFormatDescription?
        CMVideoFormatDescriptionCreateForImageBuffer(allocator: nil, imageBuffer: buffer, formatDescriptionOut: &format)
        guard let format else { return nil }
        var timing = CMSampleTimingInfo(
            duration: .invalid,
            presentationTimeStamp: CMClockGetTime(CMClockGetHostTimeClock()),
            decodeTimeStamp: .invalid
        )
        var sample: CMSampleBuffer?
        CMSampleBufferCreateReadyWithImageBuffer(
            allocator: nil, imageBuffer: buffer, formatDescription: format, sampleTiming: &timing, sampleBufferOut: &sample
        )
        return sample
    }
}
