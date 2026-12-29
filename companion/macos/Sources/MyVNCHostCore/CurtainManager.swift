// SPDX-License-Identifier: GPL-2.0-or-later

import AppKit
import CoreGraphics
import Darwin
import Foundation

// MARK: - Pure Display Descriptor & Filtering

public struct CurtainDisplayDescriptor: Equatable, Hashable, Sendable {
    public let displayID: CGDirectDisplayID
    /// From the top left of the main display, as CoreGraphics has it.
    public let frame: CGRect
    public let isVirtual: Bool
    public let isBuiltIn: Bool
    public let name: String

    public init(
        displayID: CGDirectDisplayID,
        frame: CGRect,
        isVirtual: Bool,
        isBuiltIn: Bool = false,
        name: String = ""
    ) {
        self.displayID = displayID
        self.frame = frame
        self.isVirtual = isVirtual
        self.isBuiltIn = isBuiltIn
        self.name = name
    }
}

// MARK: - Injectable Window Backend (Headless / Unit-Test Safe)

public protocol CurtainWindowHandle: AnyObject {
    var windowID: CGWindowID { get }
    var displayID: CGDirectDisplayID { get }
    func show()
    func move(to frame: CGRect)
    func close()
}

public protocol CurtainWindowBackend: AnyObject {
    func activeDisplays() -> [CurtainDisplayDescriptor]
    func makeCurtainWindow(
        for display: CurtainDisplayDescriptor,
        message: String
    ) -> CurtainWindowHandle?
    /// Calls `handler` on the main thread after the displays changed.
    func watchDisplays(_ handler: @escaping () -> Void)
    /// Calls `handler` on the main thread when Escape is pressed on this Mac's
    /// own keyboard; nil ends it.
    func watchEscape(_ handler: (() -> Void)?)
}

public extension CurtainWindowBackend {
    func watchDisplays(_ handler: @escaping () -> Void) {}
    func watchEscape(_ handler: (() -> Void)?) {}
}

// MARK: - Live AppKit Curtain Window

private final class AppKitCurtainWindowHandle: CurtainWindowHandle {
    let windowID: CGWindowID
    let displayID: CGDirectDisplayID

    private var window: NSWindow?

    init(display: CurtainDisplayDescriptor, message: String) {
        self.displayID = display.displayID

        let win = NSWindow(
            contentRect: CGRect(origin: .zero, size: display.frame.size),
            styleMask: [.borderless],
            backing: .buffered,
            defer: false
        )
        win.backgroundColor = .black
        win.isOpaque = true
        win.hasShadow = false
        win.level = .screenSaver
        win.collectionBehavior = [.canJoinAllSpaces, .fullScreenAuxiliary, .stationary, .ignoresCycle]
        win.ignoresMouseEvents = true
        win.isReleasedWhenClosed = false
        win.animationBehavior = .none

        if !message.isEmpty, let contentView = win.contentView {
            let label = NSTextField(labelWithString: message)
            label.translatesAutoresizingMaskIntoConstraints = false
            label.textColor = NSColor(white: 0.45, alpha: 0.85)
            label.font = NSFont.systemFont(ofSize: 16, weight: .regular)
            label.alignment = .center
            contentView.addSubview(label)
            NSLayoutConstraint.activate([
                label.centerXAnchor.constraint(equalTo: contentView.centerXAnchor),
                label.centerYAnchor.constraint(equalTo: contentView.centerYAnchor),
            ])
        }

        self.window = win
        self.windowID = win.windowNumber > 0 ? CGWindowID(win.windowNumber) : kCGNullWindowID
    }

    func show() {
        Self.runOnMainSync { [weak self] in
            self?.window?.orderFrontRegardless()
        }
    }

    /// Puts the curtain over `frame`, in CoreGraphics coordinates, and in front.
    ///
    /// AppKit counts from the bottom of the main display as it knows it, so its
    /// own height is the right one to turn the frame over with, even when out of
    /// date. The window can also be elsewhere than AppKit believes after a display
    /// change; setting the same frame again does nothing then, hence the nudge.
    func move(to frame: CGRect) {
        Self.runOnMainSync { [weak self] in
            guard let self, let window = self.window else { return }
            if self.actualFrame != frame {
                let height = NSScreen.screens.first?.frame.height ?? CGDisplayBounds(CGMainDisplayID()).height
                let next = CGRect(x: frame.minX, y: height - frame.maxY, width: frame.width, height: frame.height)
                if window.frame == next {
                    window.setFrame(next.offsetBy(dx: 1, dy: 0), display: false)
                }
                window.setFrame(next, display: true)
            }
            window.orderFrontRegardless()
        }
    }

    private var actualFrame: CGRect? {
        guard let list = CGWindowListCopyWindowInfo([.optionIncludingWindow], windowID) as? [[String: Any]],
              let bounds = list.first?[kCGWindowBounds as String] else { return nil }
        return CGRect(dictionaryRepresentation: bounds as! CFDictionary)
    }

    func close() {
        Self.runOnMainSync { [weak self] in
            guard let self else { return }
            self.window?.orderOut(nil)
            self.window?.close()
            self.window = nil
        }
    }

    private static func runOnMainSync(_ block: () -> Void) {
        if Thread.isMainThread {
            block()
        } else {
            DispatchQueue.main.sync(execute: block)
        }
    }
}

/// Live AppKit curtain backend covering physical `NSScreen` instances.
public final class AppKitCurtainBackend: CurtainWindowBackend {
    private let virtualDisplayDetector: ScreenSharingDetector
    private var displaysChanged: (() -> Void)?
    private var changePending = false
    private var escape: (() -> Void)?
    private var escapeTap: CFMachPort?

    public init(virtualDisplayDetector: ScreenSharingDetector = ScreenSharingDetector()) {
        self.virtualDisplayDetector = virtualDisplayDetector
    }

    public func activeDisplays() -> [CurtainDisplayDescriptor] {
        let virtualIDs = Set(virtualDisplayDetector.activeVirtualDisplayIDs())
        // Not NSScreen, which follows a display change later.
        var ids = [CGDirectDisplayID](repeating: 0, count: 32)
        var count: UInt32 = 0
        guard CGGetActiveDisplayList(UInt32(ids.count), &ids, &count) == .success else { return [] }
        return ids.prefix(Int(count)).map { id in
            let isBuiltIn = CGDisplayIsBuiltin(id) != 0
            let isMyVNC = CGDisplayVendorNumber(id) == ScreenSharingDetector.myVNCVendorID
            return CurtainDisplayDescriptor(
                displayID: id,
                frame: CGDisplayBounds(id),
                isVirtual: !isBuiltIn && (virtualIDs.contains(id) || isMyVNC),
                isBuiltIn: isBuiltIn
            )
        }
    }

    public func makeCurtainWindow(
        for display: CurtainDisplayDescriptor,
        message: String
    ) -> CurtainWindowHandle? {
        Self.runOnMainSync {
            AppKitCurtainWindowHandle(display: display, message: message)
        }
    }

    public func watchDisplays(_ handler: @escaping () -> Void) {
        displaysChanged = handler
        CGDisplayRegisterReconfigurationCallback(Self.reconfigured, Unmanaged.passUnretained(self).toOpaque())
    }

    private static let reconfigured: CGDisplayReconfigurationCallBack = { _, flags, context in
        guard !flags.contains(.beginConfigurationFlag), let context else { return }
        Unmanaged<AppKitCurtainBackend>.fromOpaque(context).takeUnretainedValue().noteDisplayChange()
    }

    deinit {
        if displaysChanged != nil {
            CGDisplayRemoveReconfigurationCallback(Self.reconfigured, Unmanaged.passUnretained(self).toOpaque())
        }
        if let escapeTap { CFMachPortInvalidate(escapeTap) }
    }

    /// One change arrives as several calls, before AppKit knows of it.
    private func noteDisplayChange() {
        DispatchQueue.main.async { [self] in
            guard !changePending else { return }
            changePending = true
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.1) { [self] in
                changePending = false
                displaysChanged?()
            }
        }
    }

    /// An event tap, because it tells which process an event came from.
    public func watchEscape(_ handler: (() -> Void)?) {
        DispatchQueue.main.async { [self] in
            escape = handler
            if let tap = escapeTap {
                CGEvent.tapEnable(tap: tap, enable: handler != nil)
                return
            }
            guard handler != nil, let tap = CGEvent.tapCreate(
                tap: .cgSessionEventTap,
                place: .headInsertEventTap,
                options: .listenOnly,
                eventsOfInterest: CGEventMask(1 << CGEventType.keyDown.rawValue),
                callback: { _, type, event, context in
                    if let context {
                        Unmanaged<AppKitCurtainBackend>.fromOpaque(context).takeUnretainedValue().tapped(type, event)
                    }
                    return Unmanaged.passUnretained(event)
                },
                userInfo: Unmanaged.passUnretained(self).toOpaque()
            ) else { return }
            escapeTap = tap
            CFRunLoopAddSource(CFRunLoopGetMain(), CFMachPortCreateRunLoopSource(nil, tap, 0), .commonModes)
        }
    }

    private func tapped(_ type: CGEventType, _ event: CGEvent) {
        if type == .tapDisabledByTimeout, escape != nil, let escapeTap {
            CGEvent.tapEnable(tap: escapeTap, enable: true)
        } else if type == .keyDown, Self.isLocalEscape(event) {
            escape?()
        }
    }

    /// The remote user's keys come from a process, those of a keyboard do not.
    static func isLocalEscape(_ event: CGEvent) -> Bool {
        event.getIntegerValueField(.keyboardEventKeycode) == 53
            && event.getIntegerValueField(.eventSourceUnixProcessID) == 0
    }

    private static func runOnMainSync<T>(_ block: () -> T) -> T {
        if Thread.isMainThread {
            return block()
        }
        return DispatchQueue.main.sync(execute: block)
    }
}

// MARK: - CurtainManager

/// Manages full-screen black privacy curtain windows over physical Mac displays
/// during a remote MDP session, exposing `activeWindowIDs` so `ScreenCaptureEncoder`
/// can exclude them via `SCContentFilter(display:excludingWindows:)`.
public final class CurtainManager {
    public static let defaultMessage = Locale.preferredLanguages.first?.hasPrefix("zh") == true
        ? "这台 Mac 正被远程使用 · 按 Esc 锁定并登录"
        : "This Mac is in use remotely · press Esc to lock it and sign in"

    private let lock = NSLock()
    private let backend: CurtainWindowBackend
    private let lockScreenHandler: () -> Bool
    private let isScreenLocked: () -> Bool
    private let guardian: CurtainGuard?

    private var windowsByDisplay: [CGDirectDisplayID: CurtainWindowHandle] = [:]
    private var _isActive: Bool = false
    private var excluded: Set<CGDirectDisplayID> = []
    private var activation = 0
    private var wasLocked = false
    private var lockTimer: DispatchSourceTimer?

    /// A sign-in this soon after a key of the remote user is theirs.
    static let remoteSignIn: TimeInterval = 10
    private var remoteKeyAt = Date.distantPast
    /// Somebody signed in at the Mac, and the curtain is gone while the session
    /// goes on. Called on the main queue.
    var onOpened: (() -> Void)?

    /// Records that the remote user pressed a key.
    public func noteRemoteKey(now: Date = Date()) {
        lock.lock()
        remoteKeyAt = now
        lock.unlock()
    }

    public init(
        backend: CurtainWindowBackend? = nil,
        lockScreenHandler: (() -> Bool)? = nil,
        isScreenLocked: @escaping () -> Bool = CompanionServer.defaultIsScreenLocked,
        guardian: CurtainGuard? = nil
    ) {
        self.guardian = guardian
        self.backend = backend ?? AppKitCurtainBackend()
        self.lockScreenHandler = lockScreenHandler ?? CurtainManager.lockScreenImmediate
        self.isScreenLocked = isScreenLocked
        self.backend.watchDisplays { [weak self] in self?.displaysChanged() }
    }

    deinit {
        deactivate()
    }

    /// Pure filter returning only valid non-virtual physical displays not in `excludedDisplayIDs`.
    public static func filterPhysicalDisplays(
        _ displays: [CurtainDisplayDescriptor],
        excluding excludedDisplayIDs: Set<CGDirectDisplayID> = []
    ) -> [CurtainDisplayDescriptor] {
        displays.filter { display in
            !display.isVirtual
                && !excludedDisplayIDs.contains(display.displayID)
                && display.frame.width > 0
                && display.frame.height > 0
        }
    }

    public var isActive: Bool {
        lock.lock()
        defer { lock.unlock() }
        return _isActive
    }

    /// Window IDs of currently displayed curtain windows, ready to be excluded
    /// in `SCContentFilter(display:excludingWindows:)`.
    public var activeWindowIDs: Set<CGWindowID> {
        lock.lock()
        defer { lock.unlock() }
        var ids = Set<CGWindowID>()
        for handle in windowsByDisplay.values where handle.windowID != kCGNullWindowID {
            ids.insert(handle.windowID)
        }
        return ids
    }

    /// Physical display IDs currently covered by curtain windows.
    public var coveredDisplayIDs: Set<CGDirectDisplayID> {
        lock.lock()
        defer { lock.unlock() }
        return Set(windowsByDisplay.keys)
    }

    /// Activates privacy curtain windows across all non-virtual physical displays.
    /// Returns the set of active curtain `CGWindowID`s.
    @discardableResult
    public func activate(
        excludingDisplayIDs: Set<CGDirectDisplayID> = [],
        message: String = CurtainManager.defaultMessage
    ) -> Set<CGWindowID> {
        lock.lock()
        _isActive = true
        activation += 1
        lock.unlock()
        // Escape at the Mac gives the lock screen, not the desktop.
        backend.watchEscape { [weak self] in self?.lockMacNow() }
        watchLock(true)
        return refresh(excludingDisplayIDs: excludingDisplayIDs, message: message)
    }

    /// Reconciles curtain windows against the current display topology (creating windows
    /// for newly attached physical displays and closing windows for removed/excluded displays).
    @discardableResult
    public func refresh(
        excludingDisplayIDs: Set<CGDirectDisplayID> = [],
        message: String = CurtainManager.defaultMessage
    ) -> Set<CGWindowID> {
        lock.lock()
        let active = _isActive
        excluded = excludingDisplayIDs
        lock.unlock()
        guard active else { return [] }

        let targets = Self.filterPhysicalDisplays(
            backend.activeDisplays(),
            excluding: excludingDisplayIDs
        )
        let targetIDs = Set(targets.map(\.displayID))

        var staleHandles: [CurtainWindowHandle] = []
        var missingDisplays: [CurtainDisplayDescriptor] = []
        var kept: [(CurtainWindowHandle, CGRect)] = []

        lock.lock()
        for (displayID, handle) in windowsByDisplay where !targetIDs.contains(displayID) {
            staleHandles.append(handle)
            windowsByDisplay.removeValue(forKey: displayID)
        }
        for display in targets {
            if let handle = windowsByDisplay[display.displayID] {
                kept.append((handle, display.frame))
            } else {
                missingDisplays.append(display)
            }
        }
        lock.unlock()

        // A display moves when another one comes, goes or changes size. Its
        // window stays behind, and would leave it open to view.
        for (handle, frame) in kept {
            handle.move(to: frame)
        }

        for handle in staleHandles {
            handle.close()
        }

        var newlyCreated: [(CGDirectDisplayID, CurtainWindowHandle)] = []
        for display in missingDisplays {
            if let handle = backend.makeCurtainWindow(
                for: display,
                message: message
            ) {
                handle.show()
                handle.move(to: display.frame)
                newlyCreated.append((display.displayID, handle))
            }
        }

        lock.lock()
        if !_isActive {
            lock.unlock()
            for (_, handle) in newlyCreated {
                handle.close()
            }
            return []
        }
        // Two refreshes at once can both find a display without a curtain.
        var spare: [CurtainWindowHandle] = []
        for (displayID, handle) in newlyCreated {
            if let old = windowsByDisplay.updateValue(handle, forKey: displayID) { spare.append(old) }
        }
        defer { spare.forEach { $0.close() } }
        guardian?.set(covered: !windowsByDisplay.isEmpty)
        var ids = Set<CGWindowID>()
        for handle in windowsByDisplay.values where handle.windowID != kCGNullWindowID {
            ids.insert(handle.windowID)
        }
        lock.unlock()
        return ids
    }

    /// Dismisses all curtain windows and clears tracked window IDs. Safe to call repeatedly.
    public func deactivate() {
        lock.lock()
        let active = _isActive
        _isActive = false
        let handles = Array(windowsByDisplay.values)
        windowsByDisplay.removeAll()
        guardian?.set(covered: false)
        lock.unlock()
        guard active else { return }

        watchLock(false)
        backend.watchEscape(nil)
        for handle in handles {
            handle.close()
        }
    }

    /// Puts every curtain where its display is now.
    private func displaysChanged() {
        lock.lock()
        let ids = excluded
        lock.unlock()
        refresh(excludingDisplayIDs: ids)
    }

    /// Follows the lock screen, which shows above the curtain. Somebody who
    /// signs in at the Mac gets the desktop; the remote user's password does not
    /// open it to the room.
    func checkLock(now: Date = Date()) {
        let locked = isScreenLocked()
        lock.lock()
        let signedIn = _isActive && wasLocked && !locked
        wasLocked = locked
        let remote = now.timeIntervalSince(remoteKeyAt) <= Self.remoteSignIn
        lock.unlock()
        if signedIn, !remote {
            deactivate()
            onOpened?()
        }
    }

    private func watchLock(_ on: Bool) {
        lock.lock()
        defer { lock.unlock() }
        lockTimer?.cancel()
        lockTimer = nil
        guard on else { return }
        wasLocked = isScreenLocked()
        let timer = DispatchSource.makeTimerSource(queue: .main)
        timer.schedule(deadline: .now() + 0.25, repeating: 0.25)
        var ticks = 0
        timer.setEventHandler { [weak self] in
            self?.checkLock()
            ticks += 1
            if ticks % 4 == 0 { self?.displaysChanged() }
        }
        timer.resume()
        lockTimer = timer
    }

    /// Locks the Mac and only then takes the curtain away, unless another
    /// session has raised it again.
    public func lockThenDeactivate() {
        lock.lock()
        let mine = activation
        lock.unlock()
        waitForLock(tries: lockMacNow() ? 30 : 0, activation: mine)
    }

    /// The same for a host that is about to end: returns once the Mac is locked,
    /// or after a second. Does nothing when no display is covered.
    func lockBeforeExit() {
        guard !coveredDisplayIDs.isEmpty, !isScreenLocked(), lockMacNow() else { return }
        for _ in 0..<20 where !isScreenLocked() { Thread.sleep(forTimeInterval: 0.05) }
    }

    private func waitForLock(tries: Int, activation mine: Int) {
        lock.lock()
        let current = activation == mine
        lock.unlock()
        guard current else { return }
        if tries == 0 || isScreenLocked() {
            deactivate()
        } else {
            DispatchQueue.main.asyncAfter(deadline: .now() + 0.1) { [self] in
                waitForLock(tries: tries - 1, activation: mine)
            }
        }
    }

    /// Locks the Mac screen immediately via `SACLockScreenImmediate` (or injected handler).
    /// Returns `true` if the lock call was invoked, or `false` safely if unavailable.
    @discardableResult
    public func lockMacNow() -> Bool {
        lockScreenHandler()
    }

    /// Dynamically resolves and invokes `SACLockScreenImmediate` from
    /// `/System/Library/PrivateFrameworks/login.framework/login`. Safe no-op if unavailable.
    @discardableResult
    public static func lockScreenImmediate() -> Bool {
        let frameworkPath = "/System/Library/PrivateFrameworks/login.framework/login"
        guard let handle = dlopen(frameworkPath, RTLD_LAZY) else {
            return false
        }
        defer { dlclose(handle) }

        guard let sym = dlsym(handle, "SACLockScreenImmediate") else {
            return false
        }
        typealias LockScreenFn = @convention(c) () -> Void
        let fn = unsafeBitCast(sym, to: LockScreenFn.self)
        fn()
        return true
    }
}
