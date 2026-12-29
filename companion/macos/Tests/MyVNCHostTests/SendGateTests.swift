// SPDX-License-Identifier: GPL-2.0-or-later

import XCTest
@testable import MyVNCHostCore

final class SendGateTests: XCTestCase {
    func testFirstPictureWaitsForTheBitrate() {
        let gate = SendGate()
        gate.awaitBitrate(until: 1)
        XCTAssertFalse(gate.admitPicture(at: 0.5))
        XCTAssertTrue(gate.admitPicture(at: 1))
        let measured = SendGate()
        measured.awaitBitrate(until: 1)
        measured.setBitrate(kbps: 2000)
        XCTAssertTrue(measured.admitPicture(at: 0.5))
    }

    /// A gate that measured a round trip.
    private func gate(roundTrip: TimeInterval = 0.02) -> SendGate {
        let gate = SendGate()
        gate.answered(gate.probeSent(at: 100), at: 100 + roundTrip)
        return gate
    }

    /// Captures at 60 Hz for `seconds` over a link of `rate` pictures a second.
    /// Returns the pictures sent and the longest time from sending to answer.
    private func run(_ gate: SendGate, rate: Double, roundTrip: TimeInterval = 0.02,
                     from start: TimeInterval = 101, seconds: Double) -> (sent: Int, worst: TimeInterval) {
        var answers: [(id: UInt64, at: TimeInterval)] = []
        var free = start, sent = 0, worst: TimeInterval = 0
        for i in 0..<Int(seconds * 60) {
            let t = start + Double(i) / 60
            while let first = answers.first, first.at <= t {
                gate.answered(first.id, at: first.at)
                answers.removeFirst()
            }
            guard gate.admitPicture(at: t) else { continue }
            free = max(free, t) + 1 / rate
            answers.append((gate.pictureSent(bytes: 1_000, at: t), free + roundTrip))
            sent += 1
            if Double(i) > seconds * 30 { worst = max(worst, free + roundTrip - t) }
        }
        for answer in answers { gate.answered(answer.id, at: answer.at) }
        return (sent, worst)
    }

    func testFastLinkSendsEverything() {
        XCTAssertEqual(run(gate(), rate: 1000, seconds: 10).sent, 600)
    }

    func testLongPathSendsEverythingOnceTheWindowHasGrown() {
        let gate = gate(roundTrip: 0.3)
        _ = run(gate, rate: 1000, roundTrip: 0.3, seconds: 5)
        XCTAssertGreaterThanOrEqual(run(gate, rate: 1000, roundTrip: 0.3, from: 110, seconds: 5).sent, 299)
    }

    func testSlowLinkBoundsTheDelayAndStaysBusy() {
        for rate in [3.0, 10, 30] {
            let result = run(gate(), rate: rate, seconds: 20)
            // One picture on the link and little more.
            XCTAssertLessThan(result.worst, 0.2 + 2 / rate, "\(rate) pictures/s")
            XCTAssertGreaterThan(Double(result.sent), rate * 20 * 0.7, "\(rate) pictures/s")
        }
    }

    func testPicturesInTheEncoderCount() {
        let gate = gate()
        for _ in 0..<SendGate.initialWindow { XCTAssertTrue(gate.admitPicture(at: 101)) }
        XCTAssertFalse(gate.admitPicture(at: 101))
        // The encoder dropped them without a word.
        XCTAssertTrue(gate.admitPicture(at: 102.5))
    }

    func testAnswerCoversEarlierPings() {
        let gate = gate()
        XCTAssertTrue(gate.admitPicture(at: 101))
        _ = gate.pictureSent(bytes: 1_000, at: 101)
        XCTAssertTrue(gate.admitPicture(at: 101.01))
        let last = gate.pictureSent(bytes: 1_000, at: 101.01)
        gate.answered(last, at: 101.03)
        XCTAssertTrue(gate.admitPicture(at: 105))
        gate.answered(last, at: 106) // repeated or unknown: no effect
        gate.answered(9_999, at: 106)
        XCTAssertTrue(gate.admitPicture(at: 106.5))
    }

    func testClosedGateOpensAfterTheTimeLimit() {
        let gate = gate()
        XCTAssertTrue(gate.admitPicture(at: 101))
        _ = gate.pictureSent(bytes: 1_000, at: 101)
        XCTAssertFalse(gate.admitPicture(at: 102.9))
        XCTAssertTrue(gate.admitPicture(at: 103))
        XCTAssertFalse(gate.admitPicture(at: 103.01)) // one only
        _ = gate.pictureSent(bytes: 1_000, at: 103.02)
        XCTAssertFalse(gate.admitPicture(at: 103.1))
    }

    func testClientThatNeverAnswersIsNotHeldBack() {
        let gate = SendGate()
        _ = gate.probeSent(at: 100)
        var sent = 0
        for i in 0..<1_800 {
            let t = 100 + Double(i) / 60
            if gate.admitPicture(at: t) {
                _ = gate.pictureSent(bytes: 1_000, at: t)
                sent += 1
            }
        }
        XCTAssertGreaterThan(sent, 1_650)
        XCTAssertTrue(gate.allowsAudio(at: 131))
    }

    func testLongerPathBecomesTheBaseline() {
        let gate = gate()
        _ = run(gate, rate: 1000, roundTrip: 0.4, seconds: 70)
        XCTAssertGreaterThan(run(gate, rate: 1000, roundTrip: 0.4, from: 172, seconds: 5).sent, 270)
    }

    func testAudioToleratesMoreAndPingsSparsely() {
        let gate = gate()
        XCTAssertTrue(gate.admitPicture(at: 100.5))
        gate.answered(gate.pictureSent(bytes: 1_000, at: 100.5), at: 100.52)
        XCTAssertNotNil(gate.audioSent(at: 101))
        XCTAssertNil(gate.audioSent(at: 101.05))
        XCTAssertFalse(gate.admitPicture(at: 101.3))
        XCTAssertTrue(gate.allowsAudio(at: 101.3))
        XCTAssertFalse(gate.allowsAudio(at: 101.6))
    }

    func testBytesInFlightAreLimited() {
        let gate = gate()
        gate.setBitrate(kbps: 4_000) // 70 kB in the 140 ms an answer may take
        XCTAssertTrue(gate.admitPicture(at: 101))
        let large = gate.pictureSent(bytes: 200_000, at: 101)
        // Small ones may follow a large picture, another large one ends that.
        XCTAssertFalse(gate.admitPicture(at: 101.01)) // too soon
        XCTAssertTrue(gate.admitPicture(at: 101.05))
        _ = gate.pictureSent(bytes: 10_000, at: 101.05)
        XCTAssertTrue(gate.admitPicture(at: 101.1))
        _ = gate.pictureSent(bytes: 140_000, at: 101.1)
        XCTAssertFalse(gate.admitPicture(at: 101.15))
        gate.answered(large, at: 101.42)
        XCTAssertFalse(gate.admitPicture(at: 102))
    }

    func testDroppedPictureFreesItsPlace() {
        let gate = gate()
        for _ in 0..<SendGate.initialWindow { XCTAssertTrue(gate.admitPicture(at: 101)) }
        XCTAssertFalse(gate.admitPicture(at: 101))
        gate.pictureDropped()
        XCTAssertTrue(gate.admitPicture(at: 101))
    }

    func testClosedGateTellsWhatTheLinkCarries() {
        let gate = gate()
        XCTAssertTrue(gate.admitPicture(at: 101))
        let first = gate.pictureSent(bytes: 1_000, at: 101)
        XCTAssertFalse(gate.admitPicture(at: 101.2))
        XCTAssertNil(gate.recentWay(at: 101.2))
        gate.arrived(bytes: 125_000)
        gate.answered(first, at: 101.7)
        XCTAssertTrue(gate.admitPicture(at: 101.7))
        XCTAssertEqual(Double(gate.recentWay(at: 101.7) ?? 0), 2000, accuracy: 1)
        XCTAssertNil(gate.recentWay(at: 104))
    }

    func testBudgetShrinksPicturesWhileManyAreSkipped() {
        var budget = PictureBudget()
        var t: TimeInterval = 100
        func run(_ seconds: Double, admitEvery n: Int) {
            for i in 0..<Int(seconds * 60) {
                budget.pictureCaptured()
                if i % n == 0 { budget.pictureAdmitted() }
                _ = budget.update(at: t)
                t += 1.0 / 60
            }
        }
        run(5, admitEvery: 1)
        XCTAssertEqual(budget.scale, 1)
        run(5, admitEvery: 10)
        XCTAssertEqual(budget.scale, PictureBudget.minScale)
        run(12, admitEvery: 1)
        XCTAssertEqual(budget.scale, 1)
    }

    func testHoldKeepsOnlyTheNewestPicture() {
        var hold = PictureHold<Int>()
        XCTAssertEqual(hold.offer(1, open: true), 1)
        XCTAssertNil(hold.offer(2, open: false))
        XCTAssertNil(hold.offer(3, open: false))
        XCTAssertNil(hold.poll(open: false))
        XCTAssertEqual(hold.poll(open: true), 3)
        XCTAssertNil(hold.poll(open: true))
        XCTAssertNil(hold.offer(4, open: false))
        XCTAssertEqual(hold.offer(5, open: true), 5)
        XCTAssertNil(hold.poll(open: true)) // 4 is out of date
    }
}
