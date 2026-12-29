// SPDX-License-Identifier: GPL-2.0-or-later

import AppKit
import CoreGraphics
import Foundation
import MyVNCHostCore
import Network
import Security
import XCTest

final class MyVNCHostTests: XCTestCase {
    // MARK: - MYC1 Wire Round-Trips

    func testAllMessageRoundTripsThroughFrameBuffer() throws {
        let serverNonce = Data(0..<32)
        let clientNonce = Data(32..<64)
        let clientProof = try computeClientProof(token: "test-token-123", serverNonce: serverNonce, clientNonce: clientNonce)
        let serverProof = try computeServerProof(token: "test-token-123", serverNonce: serverNonce, clientNonce: clientNonce)

        let hello = Hello(
            version: WireConstants.protocolVersion,
            caps: [.h264, .hevc, .virtualDisplay, .audioPCM, .windowGather, .clipboard],
            logicalW: 1920,
            logicalH: 1080,
            scaleMilli: 2000,
            maxFPS: 120,
            clientName: "MyVNC Windows"
        )
        let welcome = Welcome(
            version: WireConstants.protocolVersion,
            caps: [.h264, .hevc, .fps120, .virtualDisplay, .audioPCM, .windowGather, .clipboard],
            pixelW: 3840,
            pixelH: 2160,
            scaleMilli: 2000,
            refreshHz: 120,
            serverNonce: serverNonce,
            hostName: "Mac-Mini",
            osVersion: "macOS 15.0"
        )
        let auth = Auth(clientNonce: clientNonce, clientProof: clientProof)
        let authResult = AuthResult(ok: true, serverProof: serverProof, reason: "accepted")
        let video = VideoFrame(
            ptsUs: 1_234_567,
            codec: .hevc,
            chroma: .yuv420,
            videoFlags: VideoFrame.flagKeyframe,
            width: 2560,
            height: 1440,
            bitstream: Data([0x00, 0x00, 0x00, 0x01, 0x40, 0x01, 0x0C])
        )
        let audio = AudioFrame(
            ptsUs: 987_654,
            sampleRate: 48_000,
            channels: 2,
            format: .pcm16LE,
            pcm: Data([0x00, 0x00, 0xFF, 0x7F, 0x01, 0x80])
        )
        let cfg = ConfigureDisplay(logicalW: 1440, logicalH: 900, scaleMilli: 2000, refreshHz: 60, flags: 3)
        let changed = DisplayChanged(pixelW: 2880, pixelH: 1800, scaleMilli: 2000, refreshHz: 60, virtual: true)
        let gatherReq = GatherWindows(restore: false)
        let gatherRes = GatherResult(moved: 4, restored: 2, status: .ok)
        let pointer = PointerEvent(x: 0.25, y: 0.75, buttons: 0x01, kind: .down)
        let scroll = ScrollEvent(dx: -12.5, dy: 48.25, phase: 2)
        let key = KeyEvent(keySym: 0x0061, scanCode: 0x1E, down: true, mods: 0x08)
        let touch = TouchEvent(contacts: [
            TouchContact(contactID: 1, phase: .began, x: 0.1, y: 0.2, pressure: 0.8),
            TouchContact(contactID: 2, phase: .ended, x: 0.9, y: 0.8, pressure: 0.0),
        ])
        let clipboard = Clipboard(text: "Hello MyVNC 🌍")
        let keyframeReq = RequestKeyframe()
        let feedback = Feedback(rttMs: 18, targetBitrateKbps: 15_000, maxFPS: 120, queueDepth: 1, lossPermille: 0)
        let ping = Ping(timestampNs: 0x0102_0304_0506_0708)
        let pong = Pong(timestampNs: 0x0102_0304_0506_0708)

        let fb = FrameBuffer()
        let encodedFrames: [(MessageType, Data)] = [
            (.hello, try hello.encodeFrame()),
            (.welcome, try welcome.encodeFrame()),
            (.auth, try auth.encodeFrame()),
            (.authResult, try authResult.encodeFrame()),
            (.videoFrame, try video.encodeFrame()),
            (.audioFrame, try audio.encodeFrame()),
            (.configureDisplay, try cfg.encodeFrame()),
            (.displayChanged, try changed.encodeFrame()),
            (.gatherWindows, try gatherReq.encodeFrame()),
            (.gatherResult, try gatherRes.encodeFrame()),
            (.pointerEvent, try pointer.encodeFrame()),
            (.scrollEvent, try scroll.encodeFrame()),
            (.keyEvent, try key.encodeFrame()),
            (.touchEvent, try touch.encodeFrame()),
            (.clipboard, try clipboard.encodeFrame()),
            (.requestKeyframe, try keyframeReq.encodeFrame()),
            (.feedback, try feedback.encodeFrame()),
            (.ping, try ping.encodeFrame()),
            (.pong, try pong.encodeFrame()),
        ]

        // Coalesce all frames into one buffer to verify framing boundaries.
        var stream = Data()
        for (_, raw) in encodedFrames {
            stream.append(raw)
        }
        fb.append(stream)

        var decoded: [Frame] = []
        while let frame = try fb.nextFrame() {
            decoded.append(frame)
        }

        XCTAssertEqual(decoded.count, encodedFrames.count)
        XCTAssertEqual(try Hello.decodePayload(decoded[0].payload), hello)
        XCTAssertEqual(try Welcome.decodePayload(decoded[1].payload), welcome)
        XCTAssertEqual(try Auth.decodePayload(decoded[2].payload), auth)
        XCTAssertEqual(try AuthResult.decodePayload(decoded[3].payload), authResult)
        XCTAssertEqual(try VideoFrame.decodePayload(decoded[4].payload), video)
        XCTAssertEqual(try AudioFrame.decodePayload(decoded[5].payload), audio)
        XCTAssertEqual(try ConfigureDisplay.decodePayload(decoded[6].payload), cfg)
        XCTAssertEqual(try DisplayChanged.decodePayload(decoded[7].payload), changed)
        XCTAssertEqual(try GatherWindows.decodePayload(decoded[8].payload), gatherReq)
        XCTAssertEqual(try GatherResult.decodePayload(decoded[9].payload), gatherRes)
        XCTAssertEqual(try PointerEvent.decodePayload(decoded[10].payload), pointer)
        XCTAssertEqual(try ScrollEvent.decodePayload(decoded[11].payload), scroll)
        XCTAssertEqual(try KeyEvent.decodePayload(decoded[12].payload), key)
        XCTAssertEqual(try TouchEvent.decodePayload(decoded[13].payload), touch)
        XCTAssertEqual(try Clipboard.decodePayload(decoded[14].payload), clipboard)
        XCTAssertEqual(try RequestKeyframe.decodePayload(decoded[15].payload), keyframeReq)
        XCTAssertEqual(try Feedback.decodePayload(decoded[16].payload), feedback)
        XCTAssertEqual(try Ping.decodePayload(decoded[17].payload), ping)
        XCTAssertEqual(try Pong.decodePayload(decoded[18].payload), pong)

        // Verify header magic and type bytes on the first frame.
        let firstRaw = Array(encodedFrames[0].1)
        XCTAssertEqual(Array(firstRaw[0..<4]), [0x4D, 0x59, 0x43, 0x31])
        XCTAssertEqual(firstRaw[4], MessageType.hello.rawValue)
        XCTAssertEqual(firstRaw[5], 0)
        XCTAssertEqual(firstRaw[6], 0)
        XCTAssertEqual(firstRaw[7], 0)
    }

    // MARK: - Incremental FrameBuffer Tests

    func testFrameBufferPartialChunks() throws {
        let f1 = try Ping(timestampNs: 42).encodeFrame()
        let f2 = try Clipboard(text: "chunked").encodeFrame()
        let combined = Array(f1 + f2)

        let buffer = FrameBuffer()
        var results: [Frame] = []

        for byte in combined {
            buffer.append([byte])
            while let frame = try buffer.nextFrame() {
                results.append(frame)
            }
        }

        XCTAssertEqual(results.count, 2)
        XCTAssertEqual(try Ping.decodePayload(results[0].payload), Ping(timestampNs: 42))
        XCTAssertEqual(try Clipboard.decodePayload(results[1].payload), Clipboard(text: "chunked"))
        XCTAssertEqual(buffer.bufferedByteCount, 0)
    }

    func testFrameBufferRejectsBadMagic() {
        let buffer = FrameBuffer()
        buffer.append(Data([0x4E, 0x4F, 0x50, 0x45, 0x01, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00, 0x00]))
        XCTAssertThrowsError(try buffer.nextFrame()) { error in
            XCTAssertEqual(error as? WireError, .badMagic)
        }
    }

    func testFrameBufferRejectsOversizedPayload() {
        let tooBig = WireConstants.maxPayloadSize + 1
        var header = ByteWriter(capacity: WireConstants.headerSize)
        header.writeBytes(WireConstants.magic)
        header.writeUInt8(MessageType.videoFrame.rawValue)
        header.writeUInt8(0)
        header.writeUInt16(0)
        header.writeUInt32(tooBig)

        let buffer = FrameBuffer()
        buffer.append(header.data)
        XCTAssertThrowsError(try buffer.nextFrame()) { error in
            XCTAssertEqual(error as? WireError, .payloadTooLarge(tooBig))
        }
    }

    func testClipboardRejectsOversizedPayload() {
        let tooBig = WireConstants.maxClipboardSize + 1
        let oversizedText = String(repeating: "a", count: tooBig)
        let oversizedData = Data(repeating: 0x61, count: tooBig)

        XCTAssertThrowsError(try Clipboard(text: oversizedText).encodePayload()) { error in
            XCTAssertEqual(error as? WireError, .payloadTooLarge(UInt32(tooBig)))
        }
        XCTAssertThrowsError(try Clipboard.decodePayload(oversizedData)) { error in
            XCTAssertEqual(error as? WireError, .payloadTooLarge(UInt32(tooBig)))
        }
    }

    // MARK: - Auth HMAC Vectors

    func testHMACProofVectors() throws {
        let token = "test-token-123"
        let serverNonce = Data(0..<32)
        let clientNonce = Data(32..<64)

        let clientProof = try computeClientProof(token: token, serverNonce: serverNonce, clientNonce: clientNonce)
        let serverProof = try computeServerProof(token: token, serverNonce: serverNonce, clientNonce: clientNonce)

        let clientHex = clientProof.map { String(format: "%02x", $0) }.joined()
        let serverHex = serverProof.map { String(format: "%02x", $0) }.joined()

        XCTAssertEqual(clientHex, "c7bde22bc2e745c0ca6c65055e26fed3778e2347a55b9ac25fbafebab67c69d5")
        XCTAssertEqual(serverHex, "a4241aafa7347c2c4fd0f34e892f3c44369db5e9b797d38fa540273c3b9a30c4")

        XCTAssertTrue(constantTimeEqual(clientProof, clientProof))
        XCTAssertFalse(constantTimeEqual(clientProof, serverProof))
        XCTAssertFalse(constantTimeEqual(clientProof, Data(clientProof.dropLast())))
    }

    func testGoCrossLanguageGoldenVectors() throws {
        let token = "myvnc-test-token-42"
        let serverNonce = Data(0x10..<0x30)
        let clientNonce = Data(0x40..<0x60)

        let clientProof = try computeClientProof(token: token, serverNonce: serverNonce, clientNonce: clientNonce)
        let serverProof = try computeServerProof(token: token, serverNonce: serverNonce, clientNonce: clientNonce)
        XCTAssertEqual(
            clientProof.map { String(format: "%02x", $0) }.joined(),
            "12de9bdf37547fa0c14750fd6bc548ff2daf00042b851d57130f81300f725a64"
        )
        XCTAssertEqual(
            serverProof.map { String(format: "%02x", $0) }.joined(),
            "829fadc094dde85db4523895d4cd70d8925bded4a4ed0ca95ac32ee5193fa242"
        )

        let hello = Hello(
            version: 1,
            caps: Caps(rawValue: 0x1FF),
            logicalW: 1512,
            logicalH: 982,
            scaleMilli: 2000,
            maxFPS: 120,
            clientName: "Win11-Dev"
        )
        let expectedHelloHex = "4d59433101000000000000190001000001ff05e803d607d00078000957696e31312d446576"
        let helloFrameData = try hello.encodeFrame()
        XCTAssertEqual(helloFrameData.map { String(format: "%02x", $0) }.joined(), expectedHelloHex)
        let fb = FrameBuffer()
        fb.append(helloFrameData)
        let decodedHelloFrame = try XCTUnwrap(fb.nextFrame())
        XCTAssertEqual(decodedHelloFrame.type, MessageType.hello.rawValue)
        XCTAssertEqual(try Hello.decodePayload(decodedHelloFrame.payload), hello)

        let video = VideoFrame(
            ptsUs: 123_456_789,
            codec: .h264,
            chroma: .yuv444,
            videoFlags: VideoFrame.flagKeyframe,
            width: 3024,
            height: 1964,
            bitstream: Data([0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0x00, 0x1F])
        )
        let expectedVideoHex = "00000000075bcd15010101000bd007ac000000016742001f"
        let videoPayload = try video.encodePayload()
        XCTAssertEqual(videoPayload.map { String(format: "%02x", $0) }.joined(), expectedVideoHex)
        XCTAssertEqual(try VideoFrame.decodePayload(videoPayload), video)

        let touch = TouchEvent(contacts: [
            TouchContact(contactID: 7, phase: .began, x: 0.25, y: 0.75, pressure: 0.5),
            TouchContact(contactID: 42, phase: .ended, x: 0.5, y: 0.25, pressure: 1.0),
        ])
        let expectedTouchHex = "02000000000700003e8000003f4000003f000000002a03003f0000003e8000003f800000"
        let touchPayload = try touch.encodePayload()
        XCTAssertEqual(touchPayload.map { String(format: "%02x", $0) }.joined(), expectedTouchHex)
        XCTAssertEqual(try TouchEvent.decodePayload(touchPayload), touch)
    }

    // MARK: - Virtual Display Geometry

    func testClampDisplayGeometry() {
        // Minimum clamping
        XCTAssertEqual(
            clampDisplayGeometry(logicalW: 200, logicalH: 150, scaleMilli: 1000, refreshHz: 15),
            DisplayGeometry(pixelWidth: 640, pixelHeight: 480, scaleMilli: 1000, refreshHz: 30)
        )
        // Maximum clamping
        XCTAssertEqual(
            clampDisplayGeometry(logicalW: 4000, logicalH: 2500, scaleMilli: 2000, refreshHz: 240),
            DisplayGeometry(pixelWidth: 5120, pixelHeight: 2880, scaleMilli: 2000, refreshHz: 120)
        )
        // Odd rounding to even pixels
        let odd = clampDisplayGeometry(logicalW: 1281, logicalH: 721, scaleMilli: 1000, refreshHz: 60)
        XCTAssertEqual(odd.pixelWidth, 1280)
        XCTAssertEqual(odd.pixelHeight, 720)
        // Zero defaults
        XCTAssertEqual(
            clampDisplayGeometry(logicalW: 0, logicalH: 0, scaleMilli: 0, refreshHz: 0),
            DisplayGeometry(pixelWidth: 1920, pixelHeight: 1080, scaleMilli: 1000, refreshHz: 60)
        )
    }

    // MARK: - Annex-B Converter, Bitrate Controller, PCM Converter

    func testAnnexBConverterKeyframeAndDelta() throws {
        let sps = Data([0x67, 0x64, 0x00, 0x1F])
        let pps = Data([0x68, 0xEE, 0x3C, 0x80])
        let nalu1 = Data([0x65, 0x88, 0x84])
        let nalu2 = Data([0x41, 0x9A])

        var avcc = Data()
        avcc.append(contentsOf: [0x00, 0x00, 0x00, 0x03])
        avcc.append(nalu1)
        avcc.append(contentsOf: [0x00, 0x00, 0x00, 0x02])
        avcc.append(nalu2)

        let keyOut = try AnnexBConverter.convertLengthPrefixedToAnnexB(
            avcc,
            nalLengthSize: 4,
            parameterSets: [sps, pps],
            prependParameterSets: true
        )
        let sc = Data([0x00, 0x00, 0x00, 0x01])
        XCTAssertEqual(keyOut, sc + sps + sc + pps + sc + nalu1 + sc + nalu2)

        let deltaOut = try AnnexBConverter.convertLengthPrefixedToAnnexB(
            avcc,
            nalLengthSize: 4,
            parameterSets: [sps, pps],
            prependParameterSets: false
        )
        XCTAssertEqual(deltaOut, sc + nalu1 + sc + nalu2)

        XCTAssertThrowsError(
            try AnnexBConverter.convertLengthPrefixedToAnnexB(Data([0x00, 0x00, 0x00, 0x05, 0x01]), nalLengthSize: 4, parameterSets: [], prependParameterSets: false)
        )
        XCTAssertThrowsError(
            try AnnexBConverter.convertLengthPrefixedToAnnexB(Data(), nalLengthSize: 3, parameterSets: [], prependParameterSets: false)
        )
    }

    func testBitrateControllerAdaptation() {
        var bc = BitrateController(initialBitrateKbps: 10_000, minBitrateKbps: 1_000, maxBitrateKbps: 20_000)

        // Loss triggers backoff.
        let afterLoss = bc.apply(feedback: Feedback(rttMs: 20, targetBitrateKbps: 20_000, maxFPS: 60, queueDepth: 0, lossPermille: 50))
        XCTAssertEqual(afterLoss, 8_000)

        // Clean conditions ramp up.
        let afterClean = bc.apply(feedback: Feedback(rttMs: 15, targetBitrateKbps: 20_000, maxFPS: 60, queueDepth: 0, lossPermille: 0))
        XCTAssertGreaterThan(afterClean, afterLoss)

        // Client target cap enforced.
        let capped = bc.apply(feedback: Feedback(rttMs: 10, targetBitrateKbps: 4_000, maxFPS: 60, queueDepth: 0, lossPermille: 0))
        XCTAssertEqual(capped, 4_000)

        // Floor enforced under heavy loss.
        for _ in 0..<20 {
            _ = bc.apply(feedback: Feedback(rttMs: 300, targetBitrateKbps: 20_000, maxFPS: 60, queueDepth: 10, lossPermille: 200))
        }
        XCTAssertEqual(bc.currentBitrateKbps, 1_000)
    }

    func testPCMConverterPlanarAndInterleaved() {
        let planar = PCMConverter.float32PlanarToS16LEInterleaved(channels: [
            [0.0, 2.0, -2.0],
            [1.0, -1.0, 0.0],
        ])
        XCTAssertEqual(Array(planar), [
            0x00, 0x00, 0xFF, 0x7F, // frame 0: L=0, R=+32767
            0xFF, 0x7F, 0x01, 0x80, // frame 1: L=+32767 (clamped), R=-32767
            0x01, 0x80, 0x00, 0x00, // frame 2: L=-32767 (clamped), R=0
        ])

        let interleaved = PCMConverter.float32InterleavedToS16LE([0.0, 1.0, -1.0])
        XCTAssertEqual(Array(interleaved), [0x00, 0x00, 0xFF, 0x7F, 0x01, 0x80])
    }

    // MARK: - KeyMapper & Input Coordinate Mapping

    func testKeyMapperAndPointMapping() {
        // XT scancodes (including extended arrow key and QEMU 0x80..0xFF extended encoding)
        XCTAssertEqual(KeyMapper.keyCode(keySym: 0, scanCode: 0x1E), 0x00)   // A
        XCTAssertEqual(KeyMapper.keyCode(keySym: 0, scanCode: 0x1C), 0x24)   // Return
        XCTAssertEqual(KeyMapper.keyCode(keySym: 0, scanCode: 0xE04B), 0x7B) // Left Arrow
        XCTAssertEqual(KeyMapper.keyCode(keySym: 0, scanCode: 0xC8), 0x7E)   // Up Arrow
        XCTAssertEqual(KeyMapper.keyCode(keySym: 0, scanCode: 0xD3), 0x75)   // Forward Delete
        XCTAssertEqual(KeyMapper.keyCode(keySym: 0, scanCode: 0xDB), 0x37)   // Command / Super_L
        XCTAssertEqual(KeyMapper.keyCode(keySym: 0, scanCode: 0x9D), 0x3E)   // Right Control
        // X11 keysyms fallback
        XCTAssertEqual(KeyMapper.keyCode(keySym: 0x41, scanCode: 0), 0x00)   // 'A'
        XCTAssertEqual(KeyMapper.keyCode(keySym: 0xFF0D, scanCode: 0), 0x24) // Return
        XCTAssertEqual(KeyMapper.keyCode(keySym: 0xFFEB, scanCode: 0), 0x37) // Super_L -> Command_L
        // Unknown returns nil
        XCTAssertNil(KeyMapper.keyCode(keySym: 0x123456, scanCode: 0))

        // Normalized point mapping & clamping
        let bounds = CGRect(x: 1920, y: 100, width: 1280, height: 720)
        XCTAssertEqual(InputInjector.mapPoint(normX: -0.5, normY: 1.5, bounds: bounds), CGPoint(x: 1920, y: 819))
        XCTAssertEqual(InputInjector.mapPoint(normX: 0.0, normY: 0.0, bounds: bounds), CGPoint(x: 1920, y: 100))
        XCTAssertEqual(InputInjector.mapPoint(normX: 1.0, normY: 1.0, bounds: bounds), CGPoint(x: 3199, y: 819))
    }

    func testScrollDeltaClamping() {
        XCTAssertEqual(InputInjector.clampScrollDelta(.greatestFiniteMagnitude), Int32.max)
        XCTAssertEqual(InputInjector.clampScrollDelta(-.greatestFiniteMagnitude), Int32.min)
        XCTAssertEqual(InputInjector.clampScrollDelta(.nan), 0)
        XCTAssertEqual(InputInjector.clampScrollDelta(.infinity), 0)
        XCTAssertEqual(InputInjector.clampScrollDelta(-.infinity), 0)
        XCTAssertEqual(InputInjector.clampScrollDelta(Float(Int32.max)), Int32.max)
        XCTAssertEqual(InputInjector.clampScrollDelta(0), 0)
        XCTAssertEqual(InputInjector.clampScrollDelta(12.6), 13)
        XCTAssertEqual(InputInjector.clampScrollDelta(-12.6), -13)
    }

    func testMainDisplayPromotionOriginLayout() {
        let origins = VirtualDisplayManager.computeMainDisplayOrigins(
            virtualID: 72,
            virtualLogicalWidth: 1734,
            existingDisplays: [
                (id: 1, bounds: CGRect(x: 0, y: 0, width: 1470, height: 956)),
                (id: 2, bounds: CGRect(x: 1470, y: 0, width: 2560, height: 1440)),
                (id: 72, bounds: CGRect(x: 4030, y: 0, width: 1734, height: 964)),
            ]
        )
        XCTAssertEqual(origins[72]?.x, 0)
        XCTAssertEqual(origins[72]?.y, 0)
        XCTAssertEqual(origins[1]?.x, 1734)
        XCTAssertEqual(origins[1]?.y, 0)
        XCTAssertEqual(origins[2]?.x, 1734 + 1470)
        XCTAssertEqual(origins[2]?.y, 0)
    }

    func testRestoredLayoutKeepsTheVirtualDisplayBeside() {
        let origins = VirtualDisplayManager.restoredOrigins(
            main: 1,
            others: [(id: 1, origin: .zero, width: 1470), (id: 2, origin: CGPoint(x: -2560, y: -300), width: 2560),
                     (id: 3, origin: CGPoint(x: 1470, y: 40), width: 1920)],
            mainWidth: 1470,
            virtualID: 72
        )
        XCTAssertEqual(origins, [1: .zero, 2: CGPoint(x: -2560, y: -300), 3: CGPoint(x: 1470, y: 40), 72: CGPoint(x: 3390, y: 0)])
    }

    /// Creates a real virtual display, so it runs only on request:
    /// MYVNC_TEST_VIRTUAL_DISPLAY=1 swift test
    func testVirtualDisplayBecomesMainAndRestores() throws {
        guard ProcessInfo.processInfo.environment["MYVNC_TEST_VIRTUAL_DISPLAY"] == "1" else {
            throw XCTSkip("set MYVNC_TEST_VIRTUAL_DISPLAY=1 to rearrange this Mac's displays")
        }
        let before = CGMainDisplayID()
        for _ in 0..<5 {
            let manager = VirtualDisplayManager(enabled: true)
            manager.onLog = { print("display: \($0)") }
            defer { manager.teardown() }
            let made = manager.configure(logicalW: 1948, logicalH: 1108, scaleMilli: 1000, refreshHz: 60)
            XCTAssertTrue(made.isVirtual)
            XCTAssertEqual(CGMainDisplayID(), made.displayID)
            XCTAssertEqual(CGDisplayBounds(made.displayID).origin, .zero)
            let resized = manager.configure(logicalW: 1600, logicalH: 900, scaleMilli: 1000, refreshHz: 60)
            XCTAssertEqual(CGMainDisplayID(), resized.displayID)
            // Somebody at the Mac takes over, and the session goes on.
            manager.yieldMain()
            XCTAssertEqual(CGMainDisplayID(), before)
            XCTAssertEqual(CGDisplayBounds(resized.displayID).width, 1600)
            let later = manager.configure(logicalW: 1280, logicalH: 800, scaleMilli: 1000, refreshHz: 60)
            XCTAssertTrue(later.isVirtual)
            XCTAssertEqual(CGMainDisplayID(), before)
            manager.claimMain()
            XCTAssertEqual(CGMainDisplayID(), later.displayID)
            manager.teardown()
            Thread.sleep(forTimeInterval: 0.5)
            XCTAssertEqual(CGMainDisplayID(), before)
        }
    }

    func testModifierKeyCodeFlagMapping() {
        XCTAssertEqual(KeyMapper.modifierFlag(forKeyCode: 0x37), .maskCommand)
        XCTAssertEqual(KeyMapper.modifierFlag(forKeyCode: 0x36), .maskCommand)
        XCTAssertEqual(KeyMapper.modifierFlag(forKeyCode: 0x38), .maskShift)
        XCTAssertEqual(KeyMapper.modifierFlag(forKeyCode: 0x3C), .maskShift)
        XCTAssertEqual(KeyMapper.modifierFlag(forKeyCode: 0x3A), .maskAlternate)
        XCTAssertEqual(KeyMapper.modifierFlag(forKeyCode: 0x3B), .maskControl)
        XCTAssertEqual(KeyMapper.modifierFlag(forKeyCode: 0x39), .maskAlphaShift)
        XCTAssertNil(KeyMapper.modifierFlag(forKeyCode: 0x00)) // 'A'
    }

    func testTLSCommonNameSanitization() {
        XCTAssertEqual(TLSIdentity.sanitizeCommonName("Mac/Mini\\Host\n\r\0\u{001F}\u{007F}"), "MacMiniHost")
        XCTAssertEqual(TLSIdentity.sanitizeCommonName("  /\\\n\0  "), "MyVNC Companion")
        XCTAssertEqual(TLSIdentity.sanitizeCommonName("MyVNC Host"), "MyVNC Host")
    }

    func testTLSIdentityPersistenceKeepsStableFingerprint() throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("myvnc-tls-persist-test-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let first = try TLSIdentity.loadOrGenerate(in: dir)
        let fp1 = first.fingerprintSHA256
        XCTAssertFalse(fp1.isEmpty)
        first.cleanup()

        // Persisted PEMs must survive ephemeral keychain cleanup and reload with the exact same fingerprint.
        XCTAssertTrue(FileManager.default.fileExists(atPath: dir.appendingPathComponent("key.pem").path))
        XCTAssertTrue(FileManager.default.fileExists(atPath: dir.appendingPathComponent("cert.pem").path))

        let second = try TLSIdentity.loadOrGenerate(in: dir)
        defer { second.cleanup() }
        XCTAssertEqual(second.fingerprintSHA256, fp1)
    }

    func testTLSIdentityDisablesAutoLockAndRecoversFromForcedLock() throws {
        let identity = try TLSIdentity.generate(commonName: "LockTestHost")
        defer { identity.cleanup() }

        let settings = try XCTUnwrap(identity.keychainSettings())
        XCTAssertFalse(settings.lockOnSleep.boolValue, "ephemeral keychain must not lock on sleep")
        XCTAssertFalse(settings.useLockInterval.boolValue, "ephemeral keychain must not auto-lock after 5 minutes")

        // Simulate an external lock (e.g. `security lock-keychain -a`) and verify silent unlock.
        XCTAssertEqual(identity.lockForTesting(), errSecSuccess)
        XCTAssertEqual(identity.ensureUnlocked(), errSecSuccess)
    }

    func testPowerAssertionManagerLifecycle() {
        let mgr = PowerAssertionManager(reason: "MyVNC Unit Test")
        XCTAssertFalse(mgr.isActive)
        mgr.beginSession()
        XCTAssertTrue(mgr.isActive)
        mgr.declareUserActivity(throttled: true)
        mgr.declareUserActivity(throttled: false)
        mgr.endSession()
        XCTAssertFalse(mgr.isActive)
        // Calling endSession twice must remain safe and idempotent.
        mgr.endSession()
        XCTAssertFalse(mgr.isActive)
    }

    func testCompanionServerEphemeralPortReadyCallback() throws {
        let server = try CompanionServer(config: CompanionConfig(
            port: 0,
            token: "TEST1234",
            enableVirtualDisplay: false,
            enableAudio: false,
            enableBonjour: false
        ))
        defer { server.stop() }

        let ready = expectation(description: "listener ready")
        var boundPort: UInt16 = 0
        server.onListenerState = { result in
            if case .success(let port) = result {
                boundPort = port
                ready.fulfill()
            }
        }
        try server.start()
        wait(for: [ready], timeout: 5.0)
        XCTAssertGreaterThan(boundPort, 0)
    }

    func testScreenLockedCapEncodingRoundTrip() throws {
        let welcome = Welcome(
            version: WireConstants.protocolVersion,
            caps: [.h264, .hevc, .screenLocked],
            pixelW: 1920,
            pixelH: 1080,
            scaleMilli: 1000,
            refreshHz: 60,
            serverNonce: Data(repeating: 0x11, count: 32),
            hostName: "LockedMac",
            osVersion: "macOS 15.0"
        )
        let frameData = try welcome.encodeFrame()
        let fb = FrameBuffer()
        fb.append(frameData)
        let frame = try XCTUnwrap(try fb.nextFrame())
        let decoded = try Welcome.decodePayload(frame.payload)
        XCTAssertTrue(decoded.caps.contains(.screenLocked))
    }

    /// A Control left down by an earlier session must not turn clicks into
    /// right clicks, and is released when the next session starts.
    func testStaleModifiersDoNotReachEvents() throws {
        let injector = InputInjector()
        var events: [CGEvent] = []
        injector.post = { events.append($0) }
        var down: Set<CGKeyCode> = [0x3B, 0x38]
        injector.isKeyDown = { down.contains($0) }

        injector.resetModifiers()
        XCTAssertEqual(Set(events.map { CGKeyCode($0.getIntegerValueField(.keyboardEventKeycode)) }), [0x3B, 0x38])
        XCTAssertTrue(events.allSatisfy { $0.type == .flagsChanged && $0.flags.isDisjoint(with: [.maskControl, .maskShift]) })
        down = []
        events = []
        injector.resetModifiers()
        XCTAssertTrue(events.isEmpty)

        let display = CGMainDisplayID()
        let click = { (kind: PointerKind, buttons: UInt8) in
            injector.handlePointer(PointerEvent(x: 0.5, y: 0.5, buttons: buttons, kind: kind), displayID: display)
        }
        click(.down, 1)
        click(.up, 0)
        XCTAssertEqual(events.map(\.type), [.leftMouseDown, .leftMouseUp])
        XCTAssertTrue(events.allSatisfy { !$0.flags.contains(.maskControl) })

        // Control held by this client still makes a Control-click.
        events = []
        injector.handleKey(KeyEvent(keySym: 0xFFE3, scanCode: 0x1D, down: true, mods: 0))
        click(.down, 1)
        XCTAssertTrue(try XCTUnwrap(events.last).flags.contains(.maskControl))
    }

    /// A key event without a scancode names a character: it must type that one.
    func testCharactersKeepTheirCase() throws {
        let injector = InputInjector()
        var events: [CGEvent] = []
        injector.post = { events.append($0) }
        func text(_ e: CGEvent) -> String {
            var n = 0
            var buf = [UniChar](repeating: 0, count: 8)
            e.keyboardGetUnicodeString(maxStringLength: 8, actualStringLength: &n, unicodeString: &buf)
            return String(utf16CodeUnits: buf, count: n)
        }
        for c in "aZ09 ;:-_~{\"é世😀".unicodeScalars {
            let sym = c.value < 0x100 ? c.value : 0x0100_0000 + c.value
            for down in [true, false] {
                events = []
                injector.handleKey(KeyEvent(keySym: sym, scanCode: 0, down: down))
                let e = try XCTUnwrap(events.first, "\(c)")
                XCTAssertEqual(text(e), String(c))
                XCTAssertEqual(e.type, down ? .keyDown : .keyUp)
                XCTAssertEqual(e.flags.contains(.maskShift), "Z:_~{\"".unicodeScalars.contains(c), "\(c)")
            }
        }

        // A shortcut stays a key, and one no key has does nothing.
        injector.handleKey(KeyEvent(keySym: 0xFFEB, scanCode: 0, down: true))
        events = []
        injector.handleKey(KeyEvent(keySym: 0x61, scanCode: 0, down: true))
        injector.handleKey(KeyEvent(keySym: 0x0100_4E16, scanCode: 0, down: true))
        XCTAssertEqual(events.map { $0.getIntegerValueField(.keyboardEventKeycode) }, [0])
        XCTAssertTrue(try XCTUnwrap(events.first).flags.contains(.maskCommand))

        // A real key, with a scancode, is left to the Mac's layout.
        XCTAssertNil(KeyMapper.character(keySym: 0x41, scanCode: 0x1E))
        XCTAssertNil(KeyMapper.character(keySym: 0xFF0D, scanCode: 0))
    }

    /// macOS keeps fn after an arrow key: the next shortcut and click must not
    /// carry it.
    func testArrowKeyFlagsDoNotStick() throws {
        let injector = InputInjector()
        var events: [CGEvent] = []
        injector.post = { events.append($0) }
        let sticky: CGEventFlags = [.maskSecondaryFn, .maskNumericPad]
        injector.handleKey(KeyEvent(keySym: 0xFF53, scanCode: 0, down: true))
        XCTAssertTrue(try XCTUnwrap(events.last).flags.isSuperset(of: sticky))
        injector.handleKey(KeyEvent(keySym: 0xFFC2, scanCode: 0, down: true)) // F5
        XCTAssertEqual(try XCTUnwrap(events.last).flags.intersection(sticky), .maskSecondaryFn)

        events = []
        injector.handleKey(KeyEvent(keySym: 0xFFEB, scanCode: 0, down: true))
        injector.handleKey(KeyEvent(keySym: 0x73, scanCode: 0, down: true))
        injector.handlePointer(PointerEvent(x: 0.5, y: 0.5, buttons: 1, kind: .down), displayID: CGMainDisplayID())
        XCTAssertEqual(events.count, 3)
        XCTAssertTrue(events.allSatisfy { $0.flags.isDisjoint(with: sticky) && $0.flags.contains(.maskCommand) })
    }

    func testModeIndexPicksPixelsThenScale() {
        let modes = [(1600, 1600, 1200), (2560, 2560, 1600), (1280, 2560, 1600), (1920, 1920, 1080)]
            .map { (width: $0.0, pixelWidth: $0.1, pixelHeight: $0.2) }
        let index = { (w: Int, h: Int, scale: Int) in
            VirtualDisplayManager.modeIndex(
                for: DisplayGeometry(pixelWidth: w, pixelHeight: h, scaleMilli: scale, refreshHz: 60), in: modes)
        }
        XCTAssertEqual(index(1920, 1080, 1000), 3)
        XCTAssertEqual(index(2560, 1600, 1000), 1)
        XCTAssertEqual(index(2560, 1600, 2000), 2)
        XCTAssertNil(index(1024, 768, 1000))
    }

    func testDirectUnlockOSVersions() {
        for (version, want) in [("27.0", true), ("27.3", true), ("28.1", true), ("26.4", false), ("15.6", false), ("", false)] {
            XCTAssertEqual(CompanionServer.supportsDirectUnlock(osVersion: version), want, version)
        }
    }

    /// A locked Mac serves its lock screen only when direct unlock works there.
    func testLockedHostAcceptsSessionOnlyWithDirectUnlock() throws {
        for direct in [true, false] {
            let server = try CompanionServer(config: CompanionConfig(
                port: 0,
                token: "LOCKED9999",
                enableVirtualDisplay: false,
                enableAudio: false,
                enableBonjour: false,
                enableCurtain: false,
                lockOnDisconnect: false,
                enableLidAwake: false,
                enableAdaptiveFPS: false
            ))
            server.screenLockedProvider = { true }
            server.supportsDirectUnlock = direct
            server.enableCapturePipeline = false
            defer { server.stop() }

            let readyExp = expectation(description: "server ready")
            var boundPort: UInt16 = 0
            server.onListenerState = { result in
                if case .success(let port) = result {
                    boundPort = port
                    readyExp.fulfill()
                }
            }
            try server.start()
            wait(for: [readyExp], timeout: 5.0)

            let client = try TestMYCClient(port: boundPort)
            defer { client.close() }
            try client.connect()
            let (welcome, auth) = try client.handshake(clientName: "locked", token: "LOCKED9999")
            XCTAssertTrue(welcome.caps.contains(.screenLocked))
            XCTAssertEqual(welcome.caps.contains(.directUnlock), direct)
            XCTAssertEqual(auth.ok, direct)
            if direct {
                XCTAssertEqual(try client.nextFrame().type, MessageType.displayChanged.rawValue)
            } else {
                XCTAssertTrue(auth.reason.hasPrefix("screen_locked"))
            }
        }
    }

    // MARK: - Window Gather Geometry

    func testWindowGatherGeometry() {
        let target = CGRect(x: 1920, y: 0, width: 1280, height: 720)

        let inside = CGRect(x: 2000, y: 50, width: 600, height: 400)
        XCTAssertFalse(WindowGatherer.isOutsideDisplay(window: inside, targetDisplay: target))
        XCTAssertEqual(WindowGatherer.fitWindowRect(window: inside, targetDisplay: target), inside)

        let otherMonitor = CGRect(x: 100, y: 100, width: 800, height: 600)
        XCTAssertTrue(WindowGatherer.isOutsideDisplay(window: otherMonitor, targetDisplay: target))
        XCTAssertEqual(
            WindowGatherer.fitWindowRect(window: otherMonitor, targetDisplay: target),
            CGRect(x: 1920, y: 100, width: 800, height: 600)
        )

        let oversized = CGRect(x: -200, y: -50, width: 2560, height: 1440)
        XCTAssertEqual(
            WindowGatherer.fitWindowRect(window: oversized, targetDisplay: target),
            target
        )
    }

    // MARK: - Virtual Touch Safety

    func testVirtualTouchReportAndAvailabilitySafety() {
        let controller = VirtualTouchController()
        // In unentitled test environments isAvailable must safely report false without crashing.
        XCTAssertFalse(controller.isAvailable)
        controller.send(TouchEvent(contacts: []))
        controller.deactivate()

        let report = VirtualTouchController.encodeTouchReport(TouchEvent(contacts: [
            TouchContact(contactID: 7, phase: .began, x: 0.5, y: 1.0, pressure: 0.5),
            TouchContact(contactID: 9, phase: .ended, x: 0.0, y: 0.0, pressure: 0.0),
        ]))
        XCTAssertEqual(report.count, VirtualTouchController.reportSize)
        XCTAssertEqual(report[0], VirtualTouchController.reportID)
        XCTAssertEqual(report[1], 1) // tip switch down for contact 0
        XCTAssertEqual(report[2], 7) // contact ID
        XCTAssertEqual(report[9], 0) // tip switch up for contact 1
        XCTAssertEqual(report[10], 9)
        XCTAssertEqual(report[report.count - 1], 2) // contact count
        XCTAssertFalse(VirtualTouchController.touchReportDescriptor.isEmpty)
    }

    // MARK: - Yosei Parity Wire & Multi-Device Takeover

    func testSessionTakenOverWireRoundTripAndNewCapsBits() throws {
        XCTAssertEqual(Caps.curtain.rawValue, 1 << 10)
        XCTAssertEqual(Caps.sessionTakeover.rawValue, 1 << 11)
        XCTAssertEqual(Caps.directUnlock.rawValue, 1 << 12)
        XCTAssertEqual(Caps.ardConflict.rawValue, 1 << 13)
        XCTAssertEqual(MessageType.sessionTakenOver.rawValue, 0x14)

        let msg = SessionTakenOver(byClientName: "MacBook-Air")
        let payload = try msg.encodePayload()
        // Big-endian uint16 length (0x00, 0x0B) + UTF-8 bytes of "MacBook-Air".
        XCTAssertEqual(payload.prefix(2), Data([0x00, 0x0B]))
        XCTAssertEqual(String(data: payload.dropFirst(2), encoding: .utf8), "MacBook-Air")

        let frameBytes = try msg.encodeFrame()
        let fb = FrameBuffer()
        fb.append(frameBytes)
        let frame = try XCTUnwrap(try fb.nextFrame())
        XCTAssertEqual(frame.type, MessageType.sessionTakenOver.rawValue)
        XCTAssertEqual(try SessionTakenOver.decodePayload(frame.payload), msg)

        // Empty client name round-trips cleanly.
        let empty = SessionTakenOver(byClientName: "")
        XCTAssertEqual(try SessionTakenOver.decodePayload(try empty.encodePayload()), empty)
    }

    func testCompanionServerAuthenticatedMultiDeviceTakeover() throws {
        final class NoopCurtainBackend: CurtainWindowBackend {
            func activeDisplays() -> [CurtainDisplayDescriptor] { [] }
            func makeCurtainWindow(
                for display: CurtainDisplayDescriptor,
                message: String
            ) -> CurtainWindowHandle? { nil }
        }

        let lockQueue = DispatchQueue(label: "test.lock.counter")
        var lockCallCount = 0
        let curtain = CurtainManager(
            backend: NoopCurtainBackend(),
            lockScreenHandler: {
                lockQueue.sync { lockCallCount += 1 }
                return true
            }
        )

        let server = try CompanionServer(
            config: CompanionConfig(
                port: 0,
                token: "TAKEOVER99",
                enableVirtualDisplay: false,
                enableAudio: false,
                enableBonjour: false,
                enableCurtain: false,
                lockOnDisconnect: true,
                enableLidAwake: false,
                enableAdaptiveFPS: true
            ),
            curtainManager: curtain
        )
        server.screenLockedProvider = { false }
        server.enableCapturePipeline = false
        defer { server.stop() }

        let readyExp = expectation(description: "server ready")
        var boundPort: UInt16 = 0
        server.onListenerState = { result in
            if case .success(let port) = result {
                boundPort = port
                readyExp.fulfill()
            }
        }
        try server.start()
        wait(for: [readyExp], timeout: 5.0)
        XCTAssertGreaterThan(boundPort, 0)

        // 1. Client A connects and authenticates.
        let clientA = try TestMYCClient(port: boundPort)
        defer { clientA.close() }
        try clientA.connect()
        let (welcomeA, authA) = try clientA.handshake(clientName: "iPad-Pro", token: "TAKEOVER99")
        XCTAssertTrue(welcomeA.caps.contains(.sessionTakeover))
        XCTAssertTrue(welcomeA.caps.contains(.curtain))
        XCTAssertTrue(authA.ok)
        let dcA = try clientA.nextFrame()
        XCTAssertEqual(dcA.type, MessageType.displayChanged.rawValue)

        // 2. Unauthenticated Client B (wrong token) MUST fail auth WITHOUT displacing Client A.
        let clientB = try TestMYCClient(port: boundPort)
        defer { clientB.close() }
        try clientB.connect()
        let (_, authB) = try clientB.handshake(clientName: "Intruder", token: "WRONG-TOKEN")
        XCTAssertFalse(authB.ok)
        XCTAssertEqual(authB.reason, "invalid token")

        // Verify Client A is still alive by exchanging Ping -> Pong.
        try clientA.send(Ping(timestampNs: 777))
        let pongA = try clientA.nextFrame()
        XCTAssertEqual(pongA.type, MessageType.pong.rawValue)
        XCTAssertEqual(try Pong.decodePayload(pongA.payload).timestampNs, 777)

        // 3. Authenticated Client C connects using a fresh 6-digit one-time pairing code and takes over.
        let otc = server.generateOneTimeCode()
        XCTAssertEqual(otc.code.count, 6)

        let clientC = try TestMYCClient(port: boundPort)
        defer { clientC.close() }
        try clientC.connect()
        let (_, authC) = try clientC.handshake(clientName: "MacBook-Air", token: otc.code)
        XCTAssertTrue(authC.ok)
        let dcC = try clientC.nextFrame()
        XCTAssertEqual(dcC.type, MessageType.displayChanged.rawValue)

        // Client A must receive SessionTakenOver(byClientName: "MacBook-Air").
        let takenOverFrame = try clientA.nextFrame()
        XCTAssertEqual(takenOverFrame.type, MessageType.sessionTakenOver.rawValue)
        let takenOver = try SessionTakenOver.decodePayload(takenOverFrame.payload)
        XCTAssertEqual(takenOver.byClientName, "MacBook-Air")

        // Takeover must NOT have triggered lockOnDisconnect!
        Thread.sleep(forTimeInterval: 0.15)
        XCTAssertEqual(lockQueue.sync { lockCallCount }, 0)

        // 4. Final disconnect of Client C MUST trigger lockOnDisconnect once.
        clientC.close()
        let lockDeadline = Date().addingTimeInterval(3.0)
        while Date() < lockDeadline && lockQueue.sync(execute: { lockCallCount }) == 0 {
            Thread.sleep(forTimeInterval: 0.02)
        }
        XCTAssertEqual(lockQueue.sync { lockCallCount }, 1)
    }

    // MARK: - Cursor Shape

    func testCursorShapeWire() throws {
        let shape = CursorShape(width: 2, height: 1, hotX: 1, hotY: 0, pixels: Data([1, 2, 3, 4, 5, 6, 7, 8]))
        let payload = try shape.encodePayload()
        // The same vector is in companion/cursor_test.go.
        XCTAssertEqual(payload, Data([0, 2, 0, 1, 0, 1, 0, 0, 1, 2, 3, 4, 5, 6, 7, 8]))
        XCTAssertEqual(try CursorShape.decodePayload(payload), shape)
        XCTAssertEqual(MessageType.cursorShape.rawValue, 0x24)
        XCTAssertEqual(Caps.cursorShape.rawValue, 1 << 14)

        XCTAssertThrowsError(try CursorShape.decodePayload(payload.dropLast()))
        XCTAssertThrowsError(try CursorShape(width: 1, height: 1, hotX: 1, hotY: 0, pixels: Data(count: 4)).encodePayload())
        XCTAssertThrowsError(try CursorShape(width: 257, height: 1, hotX: 0, hotY: 0, pixels: Data(count: 257 * 4)).encodePayload())
    }

    func testCursorShapeRendering() throws {
        // Red top half, transparent bottom half.
        let image = NSImage(size: NSSize(width: 10, height: 20), flipped: true) { _ in
            NSColor(srgbRed: 1, green: 0, blue: 0, alpha: 1).setFill()
            NSRect(x: 0, y: 0, width: 10, height: 10).fill()
            return true
        }
        let shape = try XCTUnwrap(CursorCapture.shape(image: image, hotSpot: NSPoint(x: 3, y: 4), scale: 2))
        XCTAssertEqual([shape.width, shape.height, shape.hotX, shape.hotY], [20, 40, 6, 8])
        let top = (5 * 20 + 10) * 4, bottom = (35 * 20 + 10) * 4
        XCTAssertGreaterThan(shape.pixels[top], 240)
        XCTAssertEqual(shape.pixels[top + 3], 255)
        XCTAssertEqual(shape.pixels[bottom + 3], 0)

        // Oversized cursors shrink to the limit, hotspot included.
        let big = try XCTUnwrap(CursorCapture.shape(image: image, hotSpot: NSPoint(x: 10, y: 20), scale: 100))
        XCTAssertEqual([big.width, big.height, big.hotX, big.hotY], [128, 256, 127, 255])
        XCTAssertNoThrow(try big.encodePayload())
    }

    func testCursorShapeNegotiation() throws {
        let server = try CompanionServer(
            config: CompanionConfig(
                port: 0,
                token: "CURSOR9999",
                enableVirtualDisplay: false,
                enableAudio: false,
                enableBonjour: false,
                enableAdaptiveFPS: false
            )
        )
        server.screenLockedProvider = { false }
        server.enableCapturePipeline = false
        let lock = NSLock()
        var pixel: UInt8 = 1
        server.cursorProvider = { _ in
            lock.lock()
            defer { lock.unlock() }
            return CursorShape(width: 1, height: 1, hotX: 0, hotY: 0, pixels: Data(repeating: pixel, count: 4))
        }
        defer { server.stop() }

        let readyExp = expectation(description: "server ready")
        var boundPort: UInt16 = 0
        server.onListenerState = { result in
            if case .success(let port) = result {
                boundPort = port
                readyExp.fulfill()
            }
        }
        try server.start()
        wait(for: [readyExp], timeout: 5.0)

        // A client without the capability gets no shapes: its next frame is the pong.
        let old = try TestMYCClient(port: boundPort)
        defer { old.close() }
        try old.connect()
        let (welcome, _) = try old.handshake(clientName: "old", token: "CURSOR9999")
        XCTAssertTrue(welcome.caps.contains(.cursorShape))
        XCTAssertEqual(try old.nextFrame().type, MessageType.displayChanged.rawValue)
        Thread.sleep(forTimeInterval: 0.1)
        try old.send(Ping(timestampNs: 1))
        XCTAssertEqual(try old.nextFrame().type, MessageType.pong.rawValue)

        // A capable one gets the shape at once, then only changes.
        let new = try TestMYCClient(port: boundPort)
        defer { new.close() }
        try new.connect()
        _ = try new.handshake(clientName: "new", token: "CURSOR9999", caps: [.h264, .hevc, .cursorShape])
        XCTAssertEqual(try new.nextFrame().type, MessageType.displayChanged.rawValue)
        XCTAssertEqual(try CursorShape.decodePayload(new.nextFrame().payload).pixels, Data(repeating: 1, count: 4))
        Thread.sleep(forTimeInterval: 0.1)
        lock.lock()
        pixel = 2
        lock.unlock()
        XCTAssertEqual(try CursorShape.decodePayload(new.nextFrame().payload).pixels, Data(repeating: 2, count: 4))
        Thread.sleep(forTimeInterval: 0.1)
        try new.send(Ping(timestampNs: 2))
        XCTAssertEqual(try new.nextFrame().type, MessageType.pong.rawValue)
    }

    /// Reads the real system cursor where the test host has one.
    func testSystemCursorCapture() throws {
        guard NSCursor.currentSystem != nil else { throw XCTSkip("no system cursor") }
        let shape = try XCTUnwrap(CursorCapture().current(scale: 2))
        XCTAssertNoThrow(try shape.encodePayload())
        XCTAssertTrue(shape.pixels.contains { $0 != 0 })
    }
}

// Helper TLS 1.3 client over Network.framework accepting the self-signed test cert.
private final class TestMYCClient {
    let conn: NWConnection
    let queue = DispatchQueue(label: "test.myc.client.\(UUID().uuidString)")
    let buffer = FrameBuffer()
    private let lock = NSLock()
    private var frames: [Frame] = []
    private var waiters: [CheckedContinuation<Frame, Error>] = []

    init(port: UInt16) throws {
        let tls = NWProtocolTLS.Options()
        sec_protocol_options_set_min_tls_protocol_version(tls.securityProtocolOptions, .TLSv13)
        sec_protocol_options_set_verify_block(
            tls.securityProtocolOptions,
            { _, _, complete in complete(true) },
            queue
        )
        let tcp = NWProtocolTCP.Options()
        tcp.noDelay = true
        let params = NWParameters(tls: tls, tcp: tcp)
        guard let nwPort = NWEndpoint.Port(rawValue: port) else {
            throw CompanionServerError.invalidPort(port)
        }
        self.conn = NWConnection(host: .ipv4(.loopback), port: nwPort, using: params)
    }

    func connect(timeout: TimeInterval = 5.0) throws {
        let sem = DispatchSemaphore(value: 0)
        var connectErr: Error?
        conn.stateUpdateHandler = { state in
            switch state {
            case .ready:
                sem.signal()
            case .failed(let err):
                connectErr = err
                sem.signal()
            default:
                break
            }
        }
        conn.start(queue: queue)
        if sem.wait(timeout: .now() + timeout) == .timedOut {
            throw NSError(domain: "TestMYCClient", code: 1, userInfo: [NSLocalizedDescriptionKey: "connect timeout"])
        }
        if let connectErr { throw connectErr }
        startReceiving()
    }

    private func startReceiving() {
        conn.receive(minimumIncompleteLength: 1, maximumLength: 65_536) { [weak self] data, _, isComplete, error in
            guard let self else { return }
            if let data, !data.isEmpty {
                self.buffer.append(data)
                while let frame = try? self.buffer.nextFrame() {
                    self.enqueue(frame)
                }
            }
            if !isComplete && error == nil {
                self.startReceiving()
            }
        }
    }

    private func enqueue(_ frame: Frame) {
        // Answer the host's pings as a real client does.
        if frame.type == MessageType.ping.rawValue, let ping = try? Ping.decodePayload(frame.payload),
           let pong = try? Pong(timestampNs: ping.timestampNs).encodeFrame() {
            conn.send(content: pong, completion: .idempotent)
            return
        }
        lock.lock()
        if !waiters.isEmpty {
            let cont = waiters.removeFirst()
            lock.unlock()
            cont.resume(returning: frame)
        } else {
            frames.append(frame)
            lock.unlock()
        }
    }

    func send<M: WireMessage>(_ msg: M) throws {
        let data = try msg.encodeFrame()
        let sem = DispatchSemaphore(value: 0)
        var sendErr: Error?
        conn.send(content: data, completion: .contentProcessed { err in
            sendErr = err
            sem.signal()
        })
        _ = sem.wait(timeout: .now() + 5.0)
        if let sendErr { throw sendErr }
    }

    func nextFrame(timeout: TimeInterval = 5.0) throws -> Frame {
        let deadline = Date().addingTimeInterval(timeout)
        while Date() < deadline {
            lock.lock()
            if !frames.isEmpty {
                let f = frames.removeFirst()
                lock.unlock()
                return f
            }
            lock.unlock()
            Thread.sleep(forTimeInterval: 0.01)
        }
        throw NSError(domain: "TestMYCClient", code: 2, userInfo: [NSLocalizedDescriptionKey: "read frame timeout"])
    }

    func handshake(clientName: String, token: String, caps: Caps = [.h264, .hevc]) throws -> (Welcome, AuthResult) {
        try send(Hello(
            caps: caps,
            logicalW: 1280,
            logicalH: 720,
            scaleMilli: 1000,
            maxFPS: 60,
            clientName: clientName
        ))
        let welcomeFrame = try nextFrame()
        XCTAssertEqual(welcomeFrame.type, MessageType.welcome.rawValue)
        let welcome = try Welcome.decodePayload(welcomeFrame.payload)

        let clientNonce = Data(repeating: 0x22, count: WireConstants.nonceSize)
        let proof = try computeClientProof(token: token, serverNonce: welcome.serverNonce, clientNonce: clientNonce)
        try send(Auth(clientNonce: clientNonce, clientProof: proof))

        let authFrame = try nextFrame()
        XCTAssertEqual(authFrame.type, MessageType.authResult.rawValue)
        let authResult = try AuthResult.decodePayload(authFrame.payload)
        return (welcome, authResult)
    }

    func close() {
        conn.cancel()
    }
}
