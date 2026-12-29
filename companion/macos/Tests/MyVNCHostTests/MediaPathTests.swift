// SPDX-License-Identifier: GPL-2.0-or-later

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

    func testPacerFollowsAWayThatBecameSlower() throws {
        var pacer = MediaPacer()
        pacer.setBitrate(kbps: 20_000) // 10 MB/s
        pacer.reported(highest: 1000, received: 1000, at: 1)
        pacer.reported(highest: 2000, received: 1900, at: 1.125) // a lossy radio link
        XCTAssertNil(pacer.limit)
        pacer.reported(highest: 2100, received: 1940, at: 1.25)
        let first = try XCTUnwrap(pacer.limit)
        XCTAssertEqual(first, 40 * 1200 / 0.125 * 0.9, accuracy: 1)
        XCTAssertTrue(pacer.collapsed)
        // Not all at once: the way may not have been full.
        pacer.reported(highest: 2200, received: 1945, at: 1.375)
        XCTAssertEqual(try XCTUnwrap(pacer.limit), first / 2, accuracy: 1)
        // Without loss it rises, faster when it is used.
        pacer.reported(highest: 2240, received: 1985, at: 1.5)
        XCTAssertEqual(try XCTUnwrap(pacer.limit), first / 2 * 1.08, accuracy: 1)
        pacer.forgetLimit()
        XCTAssertFalse(pacer.collapsed)
    }

    func testPacerKeepsToTheLimit() {
        var pacer = MediaPacer()
        pacer.setBitrate(kbps: 20_000)
        pacer.reported(highest: 1000, received: 1000, at: 1)
        pacer.reported(highest: 1100, received: 1040, at: 1.125) // 345.6 kB/s
        var now = 1.125, sent = 0
        while sent < 345_600 {
            if pacer.take(1200, at: now) { sent += 1200 } else { now += 0.001 }
        }
        XCTAssertEqual(now - 1.125, 1, accuracy: 0.05)
    }

    func testPiecesAreChargedWithTheirSize() {
        for bytes in [1, 700, MediaWire.maxPiece, 5000] {
            let item = MediaSession.Item(payload: Data(count: bytes), at: 0, since: 0)
            XCTAssertEqual((0..<item.count).map { item.size($0) }.reduce(0, +), bytes)
            XCTAssertEqual((0..<item.count).map { item.piece($0).count }, (0..<item.count).map { item.size($0) })
        }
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
