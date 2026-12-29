// SPDX-License-Identifier: GPL-2.0-or-later

import CoreGraphics
import Foundation
@testable import MyVNCHostCore
import XCTest

// MARK: - Test Doubles

private final class MockDaemonClient: LidAwakeDaemonClient {
    var isInstalled: Bool
    var requiresApproval: Bool
    var running: Bool
    var holding: Bool = false
    var beginResult: Result<Void, Error> = .success(())
    var endResult: Result<Void, Error> = .success(())

    private(set) var beginCalls = 0
    private(set) var endCalls = 0
    private(set) var registerCalls = 0
    private(set) var unregisterCalls = 0

    init(installed: Bool, running: Bool = true, requiresApproval: Bool = false) {
        self.isInstalled = installed
        self.running = running
        self.requiresApproval = requiresApproval
    }

    func beginHold() -> Result<Void, Error> {
        beginCalls += 1
        if case .success = beginResult {
            holding = true
        }
        return beginResult
    }

    func endHold() -> Result<Void, Error> {
        endCalls += 1
        if case .success = endResult {
            holding = false
        }
        return endResult
    }

    func queryDaemonStatus() -> (running: Bool, holding: Bool) {
        (running, holding)
    }

    func registerDaemon() throws {
        registerCalls += 1
        isInstalled = true
        requiresApproval = false
    }

    func unregisterDaemon() throws {
        unregisterCalls += 1
        isInstalled = false
        running = false
        holding = false
    }
}

private final class MockFallbackHandler: LidAwakeFallbackHandler {
    private(set) var isActive: Bool = false
    private(set) var beginCalls = 0
    private(set) var endCalls = 0

    func beginFallbackHold() {
        beginCalls += 1
        isActive = true
    }

    func endFallbackHold() {
        endCalls += 1
        isActive = false
    }
}

final class MockCurtainWindow: CurtainWindowHandle {
    let windowID: CGWindowID
    let displayID: CGDirectDisplayID
    let message: String
    private(set) var frame = CGRect.null
    private(set) var shown = false
    private(set) var closed = false

    init(windowID: CGWindowID, displayID: CGDirectDisplayID, message: String) {
        self.windowID = windowID
        self.displayID = displayID
        self.message = message
    }

    func show() {
        shown = true
    }

    func move(to frame: CGRect) {
        self.frame = frame
    }

    func close() {
        closed = true
    }
}

final class MockCurtainBackend: CurtainWindowBackend {
    var displays: [CurtainDisplayDescriptor]
    private var nextWindowID: CGWindowID = 1000
    private(set) var createdWindows: [MockCurtainWindow] = []

    init(displays: [CurtainDisplayDescriptor]) {
        self.displays = displays
    }

    func activeDisplays() -> [CurtainDisplayDescriptor] {
        displays
    }

    func makeCurtainWindow(
        for display: CurtainDisplayDescriptor,
        message: String
    ) -> CurtainWindowHandle? {
        nextWindowID += 1
        let win = MockCurtainWindow(
            windowID: nextWindowID,
            displayID: display.displayID,
            message: message
        )
        createdWindows.append(win)
        return win
    }

    private(set) var displaysChanged: (() -> Void)?
    private(set) var escape: (() -> Void)?

    func watchDisplays(_ handler: @escaping () -> Void) {
        displaysChanged = handler
    }

    func watchEscape(_ handler: (() -> Void)?) {
        escape = handler
    }
}

private struct MockScreenSharingProvider: ScreenSharingSystemProvider {
    let displays: [DetectedDisplayInfo]
    let processes: [String]

    func activeDisplays() -> [DetectedDisplayInfo] {
        displays
    }

    func runningProcessNames() -> [String] {
        processes
    }
}

// MARK: - Unit Tests

final class PowerCurtainConflictTests: XCTestCase {
    // MARK: - LidAwakeManager & Pure Helpers

    func testParsePmsetSleepDisabledVariants() {
        let sampleDisabled0 = """
        System-wide power settings:
        Currently in use:
         standby              1
         SleepDisabled        0
         displaysleep         10
        """
        XCTAssertEqual(parsePmsetSleepDisabled(sampleDisabled0), false)

        let sampleDisabled1 = """
        Currently in use:
         SleepDisabled        1
         tcpkeepalive         1
        """
        XCTAssertEqual(parsePmsetSleepDisabled(sampleDisabled1), true)

        XCTAssertEqual(parsePmsetSleepDisabled("sleepdisabled: 1"), true)
        XCTAssertEqual(parsePmsetSleepDisabled("SleepDisabled=0"), false)
        XCTAssertNil(parsePmsetSleepDisabled("standby 1\ndisplaysleep 10"))
        XCTAssertNil(parsePmsetSleepDisabled(""))
    }

    func testShouldRestoreSleepOnStartupTruthTable() {
        // No marker -> never touch pmset even if user manually disabled sleep.
        XCTAssertFalse(shouldRestoreSleepOnStartup(markerExists: false, activeClients: 0))
        XCTAssertFalse(shouldRestoreSleepOnStartup(markerExists: false, activeClients: 0, sleepCurrentlyDisabled: true))

        // Marker exists + active clients -> do not restore while held.
        XCTAssertFalse(shouldRestoreSleepOnStartup(markerExists: true, activeClients: 1))
        XCTAssertFalse(shouldRestoreSleepOnStartup(markerExists: true, activeClients: 2, sleepCurrentlyDisabled: true))

        // Marker exists + no active clients -> restore when unknown or disabled.
        XCTAssertTrue(shouldRestoreSleepOnStartup(markerExists: true, activeClients: 0))
        XCTAssertTrue(shouldRestoreSleepOnStartup(markerExists: true, activeClients: 0, sleepCurrentlyDisabled: true))

        // Already restored by OS/user -> no pmset toggle needed.
        XCTAssertFalse(shouldRestoreSleepOnStartup(markerExists: true, activeClients: 0, sleepCurrentlyDisabled: false))
    }

    func testHoldMarkerStoreLifecycle() throws {
        let dir = FileManager.default.temporaryDirectory
            .appendingPathComponent("myvnc-hold-marker-test-\(UUID().uuidString)", isDirectory: true)
        defer { try? FileManager.default.removeItem(at: dir) }

        let store = HoldMarkerStore(markerURL: dir.appendingPathComponent("held"))
        XCTAssertFalse(store.exists())
        XCTAssertNil(store.readInfo())

        let fixedDate = Date(timeIntervalSince1970: 1_750_000_000)
        try store.write(pid: 4242, now: fixedDate)
        XCTAssertTrue(store.exists())

        let info = try XCTUnwrap(store.readInfo())
        XCTAssertEqual(info.pid, 4242)
        XCTAssertEqual(info.createdAtEpochSeconds, 1_750_000_000)

        try store.remove()
        XCTAssertFalse(store.exists())
        // Idempotent removal when already absent.
        try store.remove()
    }

    func testLidAwakeManagerUsesDaemonWhenInstalledAndHealthy() {
        let daemon = MockDaemonClient(installed: true, running: true)
        let fallback = MockFallbackHandler()
        let manager = LidAwakeManager(daemonClient: daemon, fallback: fallback)

        let initial = manager.status()
        XCTAssertTrue(initial.installed)
        XCTAssertTrue(initial.running)
        XCTAssertFalse(initial.holding)
        XCTAssertFalse(initial.usingFallback)

        let held = manager.beginHold()
        XCTAssertTrue(held.installed)
        XCTAssertTrue(held.running)
        XCTAssertTrue(held.holding)
        XCTAssertFalse(held.usingFallback)
        XCTAssertEqual(daemon.beginCalls, 1)
        XCTAssertEqual(fallback.beginCalls, 0)

        // Nested beginHold increments refcount without spamming XPC.
        _ = manager.beginHold()
        XCTAssertEqual(daemon.beginCalls, 1)

        // First endHold decrements refcount but keeps hold active.
        let stillHeld = manager.endHold()
        XCTAssertTrue(stillHeld.holding)
        XCTAssertEqual(daemon.endCalls, 0)

        // Final endHold releases daemon hold.
        let released = manager.endHold()
        XCTAssertFalse(released.holding)
        XCTAssertEqual(daemon.endCalls, 1)

        // Extra endHold is safe and idempotent.
        _ = manager.endHold()
        XCTAssertEqual(daemon.endCalls, 1)
    }

    func testLidAwakeManagerGracefulFallbackWhenDaemonNotInstalledOrFailing() {
        // Case 1: Daemon not installed at all.
        let missingDaemon = MockDaemonClient(installed: false, running: false)
        let fallback1 = MockFallbackHandler()
        let mgr1 = LidAwakeManager(daemonClient: missingDaemon, fallback: fallback1)

        let st1 = mgr1.beginHold()
        XCTAssertFalse(st1.installed)
        XCTAssertFalse(st1.running)
        XCTAssertTrue(st1.holding)
        XCTAssertTrue(st1.usingFallback)
        XCTAssertTrue(fallback1.isActive)
        XCTAssertEqual(missingDaemon.beginCalls, 0)

        let released1 = mgr1.endHold()
        XCTAssertFalse(released1.holding)
        XCTAssertFalse(released1.usingFallback)
        XCTAssertFalse(fallback1.isActive)

        // Case 2: Daemon installed but XPC fails -> seamless fallback.
        let brokenDaemon = MockDaemonClient(installed: true, running: false)
        brokenDaemon.beginResult = .failure(LidAwakeError.xpcUnavailable("connection refused"))
        let fallback2 = MockFallbackHandler()
        let mgr2 = LidAwakeManager(daemonClient: brokenDaemon, fallback: fallback2)

        let st2 = mgr2.beginHold()
        XCTAssertTrue(st2.installed)
        XCTAssertFalse(st2.running)
        XCTAssertTrue(st2.holding)
        XCTAssertTrue(st2.usingFallback)
        XCTAssertTrue(fallback2.isActive)
        XCTAssertEqual(brokenDaemon.beginCalls, 1)

        _ = mgr2.endHold()
        XCTAssertFalse(fallback2.isActive)
    }

    func testLaunchDaemonPlistTemplateContainsRequiredKeys() {
        let xml = LidAwakeConstants.launchDaemonPlistXML
        XCTAssertTrue(xml.contains("<string>simods.myvnc.power</string>"))
        XCTAssertTrue(xml.contains("<key>BundleProgram</key>"))
        XCTAssertTrue(xml.contains("<key>MachServices</key>"))
        XCTAssertTrue(xml.contains("<key>SuccessfulExit</key>"))
    }

    // MARK: - CurtainManager

    func testCurtainFiltersOutVirtualAndExcludedDisplays() {
        let builtIn = CurtainDisplayDescriptor(
            displayID: 1,
            frame: CGRect(x: 0, y: 0, width: 1512, height: 982),
            isVirtual: false,
            isBuiltIn: true,
            name: "Built-in Retina Display"
        )
        let external = CurtainDisplayDescriptor(
            displayID: 2,
            frame: CGRect(x: 1512, y: 0, width: 2560, height: 1440),
            isVirtual: false,
            isBuiltIn: false,
            name: "Studio Display"
        )
        let virtualDisplay = CurtainDisplayDescriptor(
            displayID: 3,
            frame: CGRect(x: 4072, y: 0, width: 1920, height: 1080),
            isVirtual: true,
            isBuiltIn: false,
            name: "MyVNC Virtual Display"
        )
        let zeroFrame = CurtainDisplayDescriptor(
            displayID: 4,
            frame: .zero,
            isVirtual: false,
            isBuiltIn: false,
            name: "Ghost"
        )

        let filtered = CurtainManager.filterPhysicalDisplays(
            [builtIn, external, virtualDisplay, zeroFrame],
            excluding: [2]
        )
        XCTAssertEqual(filtered.map(\.displayID), [1])
    }

    func testCurtainWindowTrackingRefreshDeactivateAndEscapeUnlock() {
        let builtIn = CurtainDisplayDescriptor(
            displayID: 10,
            frame: CGRect(x: 0, y: 0, width: 1440, height: 900),
            isVirtual: false,
            isBuiltIn: true,
            name: "Built-in"
        )
        let external = CurtainDisplayDescriptor(
            displayID: 20,
            frame: CGRect(x: 1440, y: 0, width: 2560, height: 1440),
            isVirtual: false,
            isBuiltIn: false,
            name: "Dell 4K"
        )
        let myVNCVirtual = CurtainDisplayDescriptor(
            displayID: 30,
            frame: CGRect(x: 4000, y: 0, width: 1920, height: 1080),
            isVirtual: true,
            isBuiltIn: false,
            name: "MyVNC Virtual Display"
        )

        let backend = MockCurtainBackend(displays: [builtIn, myVNCVirtual])
        var lockInvoked = 0
        let curtain = CurtainManager(backend: backend, lockScreenHandler: {
            lockInvoked += 1
            return true
        })

        XCTAssertFalse(curtain.isActive)
        XCTAssertTrue(curtain.activeWindowIDs.isEmpty)

        // Activate covers only the physical display, never the virtual display.
        let ids1 = curtain.activate()
        XCTAssertTrue(curtain.isActive)
        XCTAssertEqual(curtain.coveredDisplayIDs, [10])
        XCTAssertEqual(ids1.count, 1)
        XCTAssertEqual(curtain.activeWindowIDs, ids1)
        XCTAssertEqual(backend.createdWindows.count, 1)
        XCTAssertTrue(backend.createdWindows[0].shown)
        XCTAssertFalse(backend.createdWindows[0].closed)

        // Hot-plugging a second physical monitor adds a second curtain on refresh().
        backend.displays = [builtIn, external, myVNCVirtual]
        let ids2 = curtain.refresh()
        XCTAssertEqual(curtain.coveredDisplayIDs, [10, 20])
        XCTAssertEqual(ids2.count, 2)
        XCTAssertTrue(ids2.isSuperset(of: ids1))

        // Unplugging the external monitor closes only its curtain.
        backend.displays = [builtIn, myVNCVirtual]
        let ids3 = curtain.refresh()
        XCTAssertEqual(curtain.coveredDisplayIDs, [10])
        XCTAssertEqual(ids3, ids1)
        XCTAssertTrue(backend.createdWindows[1].closed)
        XCTAssertFalse(backend.createdWindows[0].closed)

        // Escape at the Mac locks it; the curtain stays until somebody signs in.
        backend.escape?()
        XCTAssertEqual(lockInvoked, 1)
        XCTAssertTrue(curtain.isActive)
        XCTAssertFalse(backend.createdWindows[0].closed)

        curtain.deactivate()
        XCTAssertTrue(backend.createdWindows[0].closed)
        XCTAssertNil(backend.escape)

        // Repeated deactivate is safe and idempotent.
        curtain.deactivate()
        XCTAssertFalse(curtain.isActive)
    }

    private func curtainFixture() -> (CurtainManager, MockCurtainBackend, setLocked: (Bool) -> Void) {
        final class Flag: @unchecked Sendable { var on = false }
        let flag = Flag()
        let backend = MockCurtainBackend(displays: [CurtainDisplayDescriptor(
            displayID: 10, frame: CGRect(x: 1920, y: 180, width: 1440, height: 900), isVirtual: false
        )])
        let curtain = CurtainManager(
            backend: backend, lockScreenHandler: { flag.on = true; return true }, isScreenLocked: { flag.on }
        )
        return (curtain, backend, { flag.on = $0 })
    }

    func testCurtainFollowsItsDisplay() {
        let (curtain, backend, _) = curtainFixture()
        curtain.activate(excludingDisplayIDs: [30])
        let moved = CGRect(x: 2560, y: 540, width: 1440, height: 900)
        backend.displays = [
            CurtainDisplayDescriptor(displayID: 10, frame: moved, isVirtual: false),
            CurtainDisplayDescriptor(displayID: 30, frame: CGRect(x: 0, y: 0, width: 2560, height: 1440), isVirtual: false),
        ]
        backend.displaysChanged?()
        XCTAssertEqual(backend.createdWindows.count, 1)
        XCTAssertEqual(backend.createdWindows[0].frame, moved)
        curtain.deactivate()
    }

    func testSigningInAtTheMacOpensTheCurtain() {
        let (curtain, backend, setLocked) = curtainFixture()
        let now = Date()
        curtain.activate()
        backend.escape?()
        curtain.checkLock(now: now)
        XCTAssertTrue(curtain.isActive)
        var opened = 0
        curtain.onOpened = { opened += 1 }
        setLocked(false)
        curtain.checkLock(now: now)
        XCTAssertFalse(curtain.isActive)
        XCTAssertEqual(opened, 1)
        curtain.checkLock(now: now)
        XCTAssertEqual(opened, 1)
    }

    func testSigningInFromAfarKeepsTheCurtain() {
        let (curtain, backend, setLocked) = curtainFixture()
        let now = Date()
        curtain.onOpened = { XCTFail("the desktop stays with the viewer") }
        curtain.activate()
        backend.escape?()
        curtain.checkLock(now: now)
        curtain.noteRemoteKey(now: now.addingTimeInterval(-3))
        setLocked(false)
        curtain.checkLock(now: now)
        XCTAssertTrue(curtain.isActive)
        curtain.deactivate()
    }

    func testDisconnectLocksBeforeTheCurtainOpens() {
        let (curtain, backend, _) = curtainFixture()
        curtain.activate()
        curtain.lockThenDeactivate()
        XCTAssertFalse(curtain.isActive)

        // A Mac that cannot lock must not keep a black screen without a session.
        let stuck = CurtainManager(backend: backend, lockScreenHandler: { false }, isScreenLocked: { false })
        stuck.activate()
        stuck.lockThenDeactivate()
        XCTAssertFalse(stuck.isActive)
    }

    func testANewSessionKeepsItsCurtainWhileTheOldOneLocks() {
        let backend = MockCurtainBackend(displays: [CurtainDisplayDescriptor(
            displayID: 10, frame: CGRect(x: 0, y: 0, width: 1440, height: 900), isVirtual: false
        )])
        var locked = false
        let curtain = CurtainManager(backend: backend, lockScreenHandler: { true }, isScreenLocked: { locked })
        curtain.activate()
        curtain.lockThenDeactivate()
        curtain.activate()
        locked = true
        RunLoop.main.run(until: Date().addingTimeInterval(0.4))
        XCTAssertTrue(curtain.isActive)
        curtain.deactivate()
    }

    func testOnlyTheMacsOwnKeyboardCountsAsEscape() throws {
        let event = try XCTUnwrap(CGEvent(keyboardEventSource: nil, virtualKey: 53, keyDown: true))
        event.setIntegerValueField(.eventSourceUnixProcessID, value: 0)
        XCTAssertTrue(AppKitCurtainBackend.isLocalEscape(event))
        event.setIntegerValueField(.eventSourceUnixProcessID, value: Int64(getpid()))
        XCTAssertFalse(AppKitCurtainBackend.isLocalEscape(event))
    }

    func testIdentityImportIsTriedAgain() throws {
        var calls = 0
        XCTAssertEqual(try TLSIdentity.retryingImport { () throws -> Int in
            calls += 1
            if calls < 3 { throw TLSIdentityError.missingIdentity }
            return calls
        }, 3)
        XCTAssertThrowsError(try TLSIdentity.retryingImport { () throws -> Int in throw TLSIdentityError.missingIdentity })
    }

    // MARK: - ScreenSharingDetector

    func testScreenSharingDetectorPositiveHighPerformanceVirtualDisplay() {
        let appleVirtual = DetectedDisplayInfo(
            displayID: 99,
            vendorNumber: ScreenSharingDetector.appleVendorID,
            modelNumber: 0x1001,
            isBuiltIn: false,
            productName: "Virtual Display",
            ioRegistryClassName: "CGVirtualDisplay",
            isVirtualHint: true
        )
        let detector = ScreenSharingDetector(
            provider: MockScreenSharingProvider(
                displays: [appleVirtual],
                processes: ["WindowServer", "screensharingd", "ScreensharingAgent"]
            )
        )

        XCTAssertTrue(detector.isHighPerformanceHoldingScreens())
        XCTAssertEqual(detector.activeVirtualDisplayIDs(), [99])

        let snap = detector.snapshot()
        XCTAssertTrue(snap.isHighPerformanceHoldingScreens)
        XCTAssertTrue(snap.screenSharingProcessActive)
        XCTAssertEqual(snap.appleVirtualDisplayIDs, [99])
    }

    func testScreenSharingDetectorNegativePhysicalDisplaysOnly() {
        let builtIn = DetectedDisplayInfo(
            displayID: 1,
            vendorNumber: ScreenSharingDetector.appleVendorID,
            modelNumber: 0xA040,
            isBuiltIn: true,
            productName: "Color LCD",
            ioRegistryClassName: "AppleCLCD2",
            isVirtualHint: false
        )
        let external = DetectedDisplayInfo(
            displayID: 2,
            vendorNumber: 0x10AC, // Dell
            modelNumber: 0xD0F1,
            isBuiltIn: false,
            productName: "DELL U2723QE",
            ioRegistryClassName: "IODisplayConnect",
            isVirtualHint: false
        )
        let detector = ScreenSharingDetector(
            provider: MockScreenSharingProvider(
                displays: [builtIn, external],
                processes: ["WindowServer", "screensharingd"]
            )
        )

        XCTAssertFalse(detector.isHighPerformanceHoldingScreens())
        XCTAssertTrue(detector.activeVirtualDisplayIDs().isEmpty)
    }

    func testScreenSharingDetectorNegativeWhenProcessInactiveOrOnlyMyVNCVirtualOrSidecar() {
        let appleVirtual = DetectedDisplayInfo(
            displayID: 50,
            vendorNumber: ScreenSharingDetector.appleVendorID,
            isBuiltIn: false,
            productName: "Apple Virtual Display",
            isVirtualHint: true
        )
        // Virtual display present, but screensharingd is NOT running -> false.
        let noProcessDetector = ScreenSharingDetector(
            provider: MockScreenSharingProvider(
                displays: [appleVirtual],
                processes: ["WindowServer", "Finder"]
            )
        )
        XCTAssertFalse(noProcessDetector.isHighPerformanceHoldingScreens())
        XCTAssertEqual(noProcessDetector.activeVirtualDisplayIDs(), [50])

        // MyVNC's own virtual display + Sidecar active while screensharingd runs -> false.
        let myVNCDisplay = DetectedDisplayInfo(
            displayID: 60,
            vendorNumber: ScreenSharingDetector.myVNCVendorID,
            modelNumber: 0x0001,
            isBuiltIn: false,
            productName: "MyVNC Virtual Display",
            isVirtualHint: true
        )
        let sidecarDisplay = DetectedDisplayInfo(
            displayID: 61,
            vendorNumber: ScreenSharingDetector.appleVendorID,
            isBuiltIn: false,
            productName: "Sidecar Display",
            ioRegistryClassName: "SidecarDisplay",
            isVirtualHint: true
        )
        let ownDisplayDetector = ScreenSharingDetector(
            provider: MockScreenSharingProvider(
                displays: [myVNCDisplay, sidecarDisplay],
                processes: ["screensharingd"]
            )
        )
        XCTAssertFalse(ownDisplayDetector.isHighPerformanceHoldingScreens())
        XCTAssertEqual(ownDisplayDetector.activeVirtualDisplayIDs(), [60, 61])

        // Explicit ownVirtualDisplayIDs exclusion also prevents false positives.
        let explicitExcludeDetector = ScreenSharingDetector(
            provider: MockScreenSharingProvider(
                displays: [appleVirtual],
                processes: ["screensharingd"]
            )
        )
        XCTAssertFalse(explicitExcludeDetector.isHighPerformanceHoldingScreens(ownVirtualDisplayIDs: [50]))
    }

    func testScreenSharingDetectorMixedOwnAndAppleVirtualDisplays() {
        let builtIn = DetectedDisplayInfo(
            displayID: 1,
            vendorNumber: ScreenSharingDetector.appleVendorID,
            isBuiltIn: true,
            productName: "Color LCD"
        )
        let myVNC = DetectedDisplayInfo(
            displayID: 2,
            vendorNumber: ScreenSharingDetector.myVNCVendorID,
            modelNumber: 1,
            isBuiltIn: false,
            productName: "MyVNC Virtual Display",
            isVirtualHint: true
        )
        let ardVirtual = DetectedDisplayInfo(
            displayID: 3,
            vendorNumber: ScreenSharingDetector.unknownVendorID,
            isBuiltIn: false,
            productName: "Virtual Display",
            isVirtualHint: true
        )
        let detector = ScreenSharingDetector(
            provider: MockScreenSharingProvider(
                displays: [builtIn, myVNC, ardVirtual],
                processes: ["/System/Library/CoreServices/RemoteManagement/screensharingd"]
            )
        )

        let snap = detector.snapshot(ownVirtualDisplayIDs: [2])
        XCTAssertTrue(snap.isHighPerformanceHoldingScreens)
        XCTAssertEqual(snap.appleVirtualDisplayIDs, [3])
        XCTAssertEqual(snap.allVirtualDisplayIDs, [2, 3])
    }
}
