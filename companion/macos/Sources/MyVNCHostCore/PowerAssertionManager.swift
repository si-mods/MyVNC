// SPDX-License-Identifier: GPL-2.0-or-later

import Foundation
import IOKit.pwr_mgt

/// Holds IOKit power management assertions while a remote MDP session is active
/// so macOS (especially clamshell MacBooks) never dims/sleeps the display or
/// auto-locks the screen mid-session, matching Apple's `screensharingd`.
public final class PowerAssertionManager {
    private let lock = NSLock()
    private var displayAssertionID: IOPMAssertionID = IOPMAssertionID(kIOPMNullAssertionID)
    private var systemAssertionID: IOPMAssertionID = IOPMAssertionID(kIOPMNullAssertionID)
    private var activityAssertionID: IOPMAssertionID = IOPMAssertionID(kIOPMNullAssertionID)
    private var lastActivityTime: Date = .distantPast
    private var active = false

    private let reason: String

    public init(reason: String = "MyVNC MDP remote session") {
        self.reason = reason
    }

    deinit {
        endSession()
    }

    public var isActive: Bool {
        lock.lock()
        defer { lock.unlock() }
        return active
    }

    public func beginSession() {
        lock.lock()
        defer { lock.unlock() }

        let cfReason = reason as CFString
        _ = IOPMAssertionDeclareUserActivity(cfReason, kIOPMUserActiveLocal, &activityAssertionID)
        lastActivityTime = Date()

        if displayAssertionID == IOPMAssertionID(kIOPMNullAssertionID) {
            var id: IOPMAssertionID = IOPMAssertionID(kIOPMNullAssertionID)
            let status = IOPMAssertionCreateWithName(
                kIOPMAssertionTypePreventUserIdleDisplaySleep as CFString,
                IOPMAssertionLevel(kIOPMAssertionLevelOn),
                cfReason,
                &id
            )
            if status == kIOReturnSuccess {
                displayAssertionID = id
            }
        }

        if systemAssertionID == IOPMAssertionID(kIOPMNullAssertionID) {
            var id: IOPMAssertionID = IOPMAssertionID(kIOPMNullAssertionID)
            let status = IOPMAssertionCreateWithName(
                kIOPMAssertionTypePreventUserIdleSystemSleep as CFString,
                IOPMAssertionLevel(kIOPMAssertionLevelOn),
                cfReason,
                &id
            )
            if status == kIOReturnSuccess {
                systemAssertionID = id
            }
        }

        active = true
    }

    /// Declares local user activity to keep WindowServer's HID idle timer reset
    /// during remote pointer/keyboard input and periodic heartbeats.
    public func declareUserActivity(throttled: Bool = true) {
        lock.lock()
        defer { lock.unlock() }
        guard active else { return }
        let now = Date()
        if throttled && now.timeIntervalSince(lastActivityTime) < 15.0 {
            return
        }
        _ = IOPMAssertionDeclareUserActivity(reason as CFString, kIOPMUserActiveLocal, &activityAssertionID)
        lastActivityTime = now
    }

    public func endSession() {
        lock.lock()
        defer { lock.unlock() }

        if displayAssertionID != IOPMAssertionID(kIOPMNullAssertionID) {
            IOPMAssertionRelease(displayAssertionID)
            displayAssertionID = IOPMAssertionID(kIOPMNullAssertionID)
        }
        if systemAssertionID != IOPMAssertionID(kIOPMNullAssertionID) {
            IOPMAssertionRelease(systemAssertionID)
            systemAssertionID = IOPMAssertionID(kIOPMNullAssertionID)
        }
        if activityAssertionID != IOPMAssertionID(kIOPMNullAssertionID) {
            IOPMAssertionRelease(activityAssertionID)
            activityAssertionID = IOPMAssertionID(kIOPMNullAssertionID)
        }
        active = false
    }
}
