import XCTest
@testable import MyVNCHostCore

final class MediaPathTests: XCTestCase {
    func testParityOnlyOnALongWayThatLoses() {
        var plan = ParityPlan()
        plan.reported(highest: 200, received: 100) // before the path was up
        XCTAssertEqual(plan.groups(pieces: 20, roundTrip: 0.1), 0)
        plan.reported(highest: 1200, received: 1100)
        XCTAssertEqual(plan.groups(pieces: 20, roundTrip: 0.1), 0)
        plan.reported(highest: 2200, received: 2095) // 0.5 %
        XCTAssertEqual(plan.groups(pieces: 20, roundTrip: 0.1), 2)
        XCTAssertEqual(plan.groups(pieces: 21, roundTrip: 0.1), 3)
        XCTAssertEqual(plan.groups(pieces: 20, roundTrip: 0.004), 0)
        plan.reported(highest: 3200, received: 3075) // 2 %
        XCTAssertEqual(plan.groups(pieces: 1, roundTrip: 0.1), 1)
        XCTAssertEqual(plan.groups(pieces: 20, roundTrip: 0.1), 4)
        for i in 1...200 { plan.reported(highest: 3200 + UInt64(i) * 100, received: 3075 + UInt64(i) * 100) }
        XCTAssertEqual(plan.groups(pieces: 20, roundTrip: 0.1), 0)
    }

    private func report(echo: UInt64 = 0, highest: UInt64 = 0) -> MediaReport {
        var w = ByteWriter()
        w.writeUInt8(MediaWire.status)
        w.writeUInt64(echo)
        w.writeUInt64(highest)
        w.writeUInt32(0)
        w.writeUInt32(0)
        w.writeUInt8(0)
        return MediaReport(w.data)!
    }

    private func rise(_ path: inout MediaPath, at now: TimeInterval) {
        guard case .probe(let nonce) = path.reported(report(), at: now) else { return XCTFail("no probe") }
        XCTAssertEqual(path.reported(report(echo: nonce &+ 1), at: now), .probe(nonce))
        XCTAssertEqual(path.reported(report(echo: nonce), at: now), .up)
        XCTAssertTrue(path.onUDP)
    }

    func testUDPNeedsAProbeThatCameBack() {
        var path = MediaPath()
        XCTAssertFalse(path.failed(at: 100))
        rise(&path, at: 100)
        XCTAssertFalse(path.failed(at: 100.9))
    }

    func testSilenceGoesBackToTCPAndWaitsLonger() {
        var path = MediaPath()
        rise(&path, at: 100)
        XCTAssertTrue(path.failed(at: 101.1))
        XCTAssertFalse(path.failed(at: 102))
        XCTAssertEqual(path.reported(report(), at: 105), .none)
        rise(&path, at: 107)
        XCTAssertTrue(path.failed(at: 109))
        XCTAssertEqual(path.reported(report(), at: 118), .none)
        rise(&path, at: 119.1)
    }

    func testReportsWithoutProgressMeanNothingArrives() {
        var path = MediaPath()
        rise(&path, at: 100)
        for i in 0...30 {
            let now = 100 + Double(i) * 0.05
            path.sent(UInt64(i + 1), at: now)
            _ = path.reported(report(highest: 0), at: now)
            if now > 101.01 { return XCTAssertTrue(path.failed(at: now)) }
            XCTAssertFalse(path.failed(at: now))
        }
        XCTFail("UDP kept")
    }

    func testPacerSpreadsALargePicture() {
        var pacer = MediaPacer()
        pacer.setBitrate(kbps: 10_000) // 40 Mbit/s: 5 bytes a microsecond
        var now = 1.0, sent = 0
        while sent < 500_000 {
            if pacer.take(1200, at: now) { sent += 1200 } else { now += 0.001 }
        }
        XCTAssertEqual(now - 1, 0.095, accuracy: 0.01)
    }

    func testSealedDatagramOpensOnlyUnchanged() throws {
        let key = Data((0..<32).map { UInt8($0) })
        var out = MediaSeal(key: key, session: 5)
        let datagram = try XCTUnwrap(out.seal(Data("picture".utf8)))
        // The same as companion.TestMediaSealVector.
        XCTAssertEqual(datagram.map { String(format: "%02x", $0) }.joined(), "00000005000000000000000165bfdc88318655ee79878d1b4810bfed9bfed32ca6f96b")
        let opened = try XCTUnwrap(MediaSeal(key: key, session: 5).open(datagram))
        XCTAssertEqual(opened.counter, 1)
        XCTAssertEqual(opened.plain, Data("picture".utf8))
        XCTAssertNil(MediaSeal(key: key, session: 6).open(datagram))
        var forged = datagram
        forged[11] ^= 1
        XCTAssertNil(MediaSeal(key: key, session: 5).open(forged))
    }

    func testReportDecodesRequests() {
        var w = ByteWriter()
        w.writeUInt8(MediaWire.status)
        w.writeUInt64(1)
        w.writeUInt64(2)
        w.writeUInt32(3)
        w.writeUInt32(4)
        w.writeUInt8(1)
        w.writeUInt8(1)
        w.writeUInt32(9)
        w.writeUInt16(2)
        w.writeUInt16(5)
        let report = MediaReport(w.data)
        XCTAssertEqual(report?.videoDone, 3)
        XCTAssertEqual(report?.asks, [.init(stream: 1, number: 9, first: 2, count: 5)])
        XCTAssertNil(MediaReport(w.data.dropLast()))
    }
}
