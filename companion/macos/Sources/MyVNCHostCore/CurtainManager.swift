import AppKit
import CoreGraphics
import Darwin
import Foundation

// MARK: - Pure Display Descriptor & Filtering

public struct CurtainDisplayDescriptor: Equatable, Hashable, Sendable {
    public let displayID: CGDirectDisplayID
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
    func close()
}

public protocol CurtainWindowBackend: AnyObject {
    func activeDisplays() -> [CurtainDisplayDescriptor]
    func makeCurtainWindow(
        for display: CurtainDisplayDescriptor,
        message: String,
        onEscapeUnlock: (() -> Void)?
    ) -> CurtainWindowHandle?
}

// MARK: - Live AppKit Curtain Window

private final class AppKitCurtainWindowHandle: CurtainWindowHandle {
    let windowID: CGWindowID
    let displayID: CGDirectDisplayID

    private var window: NSWindow?
    private var keyMonitor: Any?

    init(
        display: CurtainDisplayDescriptor,
        message: String,
        onEscapeUnlock: (() -> Void)?
    ) {
        self.displayID = display.displayID

        let win = NSWindow(
            contentRect: display.frame,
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
        win.setFrame(display.frame, display: true)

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

        if let onEscapeUnlock {
            self.keyMonitor = NSEvent.addGlobalMonitorForEvents(matching: .keyDown) { event in
                if event.keyCode == 53 { // Escape
                    onEscapeUnlock()
                }
            }
        }
    }

    func show() {
        Self.runOnMainSync { [weak self] in
            self?.window?.orderFrontRegardless()
        }
    }

    func close() {
        Self.runOnMainSync { [weak self] in
            guard let self else { return }
            if let monitor = self.keyMonitor {
                NSEvent.removeMonitor(monitor)
                self.keyMonitor = nil
            }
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

    public init(virtualDisplayDetector: ScreenSharingDetector = ScreenSharingDetector()) {
        self.virtualDisplayDetector = virtualDisplayDetector
    }

    public func activeDisplays() -> [CurtainDisplayDescriptor] {
        let virtualIDs = Set(virtualDisplayDetector.activeVirtualDisplayIDs())
        return Self.runOnMainSync {
            NSScreen.screens.compactMap { screen in
                guard let screenNumber = screen.deviceDescription[NSDeviceDescriptionKey("NSScreenNumber")] as? NSNumber else {
                    return nil
                }
                let displayID = CGDirectDisplayID(screenNumber.uint32Value)
                let vendor = CGDisplayVendorNumber(displayID)
                let isBuiltIn = CGDisplayIsBuiltin(displayID) != 0
                let name = screen.localizedName
                let isMyVNCVirtual = vendor == ScreenSharingDetector.myVNCVendorID
                    || name.localizedCaseInsensitiveContains("myvnc")
                let isVirtual = !isBuiltIn && (virtualIDs.contains(displayID) || isMyVNCVirtual)
                return CurtainDisplayDescriptor(
                    displayID: displayID,
                    frame: screen.frame,
                    isVirtual: isVirtual,
                    isBuiltIn: isBuiltIn,
                    name: name
                )
            }
        }
    }

    public func makeCurtainWindow(
        for display: CurtainDisplayDescriptor,
        message: String,
        onEscapeUnlock: (() -> Void)?
    ) -> CurtainWindowHandle? {
        Self.runOnMainSync {
            AppKitCurtainWindowHandle(
                display: display,
                message: message,
                onEscapeUnlock: onEscapeUnlock
            )
        }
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
    public static let defaultMessage = "Remote session active — press Esc to unlock"

    private let lock = NSLock()
    private let backend: CurtainWindowBackend
    private let lockScreenHandler: () -> Bool

    private var windowsByDisplay: [CGDirectDisplayID: CurtainWindowHandle] = [:]
    private var _isActive: Bool = false

    /// Optional callback fired if the local user dismisses the curtain via Escape.
    public var onLocalUnlock: (() -> Void)?

    public init(
        backend: CurtainWindowBackend? = nil,
        lockScreenHandler: (() -> Bool)? = nil
    ) {
        self.backend = backend ?? AppKitCurtainBackend()
        self.lockScreenHandler = lockScreenHandler ?? CurtainManager.lockScreenImmediate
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
        lock.unlock()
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
        lock.unlock()
        guard active else { return [] }

        let targets = Self.filterPhysicalDisplays(
            backend.activeDisplays(),
            excluding: excludingDisplayIDs
        )
        let targetIDs = Set(targets.map(\.displayID))

        var staleHandles: [CurtainWindowHandle] = []
        var missingDisplays: [CurtainDisplayDescriptor] = []

        lock.lock()
        for (displayID, handle) in windowsByDisplay where !targetIDs.contains(displayID) {
            staleHandles.append(handle)
            windowsByDisplay.removeValue(forKey: displayID)
        }
        for display in targets where windowsByDisplay[display.displayID] == nil {
            missingDisplays.append(display)
        }
        lock.unlock()

        for handle in staleHandles {
            handle.close()
        }

        let escapeHandler: () -> Void = { [weak self] in
            guard let self else { return }
            self.deactivate()
            self.onLocalUnlock?()
        }

        var newlyCreated: [(CGDirectDisplayID, CurtainWindowHandle)] = []
        for display in missingDisplays {
            if let handle = backend.makeCurtainWindow(
                for: display,
                message: message,
                onEscapeUnlock: escapeHandler
            ) {
                handle.show()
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
        for (displayID, handle) in newlyCreated {
            windowsByDisplay[displayID] = handle
        }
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
        _isActive = false
        let handles = Array(windowsByDisplay.values)
        windowsByDisplay.removeAll()
        lock.unlock()

        for handle in handles {
            handle.close()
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
