import CGVirtualDisplayBridge
import CoreGraphics
import Foundation

public struct DisplayGeometry: Equatable, Sendable {
    public let pixelWidth: Int
    public let pixelHeight: Int
    public let scaleMilli: Int
    public let refreshHz: Int

    public init(pixelWidth: Int, pixelHeight: Int, scaleMilli: Int, refreshHz: Int) {
        self.pixelWidth = pixelWidth
        self.pixelHeight = pixelHeight
        self.scaleMilli = scaleMilli
        self.refreshHz = refreshHz
    }

    public var scaleFactor: Double {
        Double(scaleMilli) / 1000.0
    }
}

public enum DisplayBounds {
    public static let minWidth = 640
    public static let minHeight = 480
    public static let maxWidth = 5120
    public static let maxHeight = 2880
    public static let defaultLogicalWidth = 1920
    public static let defaultLogicalHeight = 1080
    public static let minScaleMilli = 1000
    public static let maxScaleMilli = 3000
    public static let minRefreshHz = 30
    public static let maxRefreshHz = 120
}

/// Pure clamping helper converting requested logical dimensions, HiDPI scale (x1000),
/// and refresh rate into valid, even backing pixel dimensions.
public func clampDisplayGeometry(
    logicalW: Int,
    logicalH: Int,
    scaleMilli: Int,
    refreshHz: Int
) -> DisplayGeometry {
    let safeScaleMilli: Int
    if scaleMilli <= 0 {
        safeScaleMilli = DisplayBounds.minScaleMilli
    } else {
        safeScaleMilli = min(max(scaleMilli, DisplayBounds.minScaleMilli), DisplayBounds.maxScaleMilli)
    }

    let safeRefreshHz: Int
    if refreshHz <= 0 {
        safeRefreshHz = 60
    } else {
        safeRefreshHz = min(max(refreshHz, DisplayBounds.minRefreshHz), DisplayBounds.maxRefreshHz)
    }

    let baseLogicalW = logicalW > 0 ? logicalW : DisplayBounds.defaultLogicalWidth
    let baseLogicalH = logicalH > 0 ? logicalH : DisplayBounds.defaultLogicalHeight

    let scale = Double(safeScaleMilli) / 1000.0
    let scaledW = Int((Double(baseLogicalW) * scale).rounded())
    let scaledH = Int((Double(baseLogicalH) * scale).rounded())

    let clampedW = min(max(scaledW, DisplayBounds.minWidth), DisplayBounds.maxWidth)
    let clampedH = min(max(scaledH, DisplayBounds.minHeight), DisplayBounds.maxHeight)

    let evenW = max(DisplayBounds.minWidth, clampedW & ~1)
    let evenH = max(DisplayBounds.minHeight, clampedH & ~1)

    return DisplayGeometry(
        pixelWidth: evenW,
        pixelHeight: evenH,
        scaleMilli: safeScaleMilli,
        refreshHz: safeRefreshHz
    )
}

public struct DisplayConfigurationResult: Equatable, Sendable {
    public let displayID: CGDirectDisplayID
    public let geometry: DisplayGeometry
    public let isVirtual: Bool

    public init(displayID: CGDirectDisplayID, geometry: DisplayGeometry, isVirtual: Bool) {
        self.displayID = displayID
        self.geometry = geometry
        self.isVirtual = isVirtual
    }
}

/// Manages lifecycle of an optional CGVirtualDisplay, falling back cleanly to
/// CGMainDisplayID() when disabled or unavailable on the running macOS host.
public final class VirtualDisplayManager {
    /// Receives diagnostics; set before the first configure.
    public var onLog: ((String) -> Void)?

    private let lock = NSLock()
    private let enabled: Bool
    private let displayName: String
    private var handle: MVVirtualDisplayHandle?
    private var previousMainDisplayID: CGDirectDisplayID?
    private var savedDisplayOrigins: [CGDirectDisplayID: CGPoint] = [:]
    private var _activeDisplayID: CGDirectDisplayID
    private var _isVirtual: Bool = false
    private var _currentGeometry: DisplayGeometry

    public init(enabled: Bool, name: String = "MyVNC Virtual Display") {
        self.enabled = enabled
        self.displayName = name
        let mainID = CGMainDisplayID()
        self._activeDisplayID = mainID
        self._currentGeometry = Self.readDisplayGeometry(displayID: mainID, fallbackRefreshHz: 60)
    }

    deinit {
        teardown()
    }

    public static var isSupported: Bool {
        MVVirtualDisplayHandle.isSupported()
    }

    public var activeDisplayID: CGDirectDisplayID {
        lock.lock()
        defer { lock.unlock() }
        return _activeDisplayID
    }

    public var isVirtual: Bool {
        lock.lock()
        defer { lock.unlock() }
        return _isVirtual
    }

    public var currentGeometry: DisplayGeometry {
        lock.lock()
        defer { lock.unlock() }
        return _currentGeometry
    }

    public func bounds() -> CGRect {
        CGDisplayBounds(activeDisplayID)
    }

    @discardableResult
    public func configure(
        logicalW: UInt16,
        logicalH: UInt16,
        scaleMilli: UInt16,
        refreshHz: UInt16
    ) -> DisplayConfigurationResult {
        lock.lock()
        defer { lock.unlock() }

        let target = clampDisplayGeometry(
            logicalW: Int(logicalW),
            logicalH: Int(logicalH),
            scaleMilli: Int(scaleMilli),
            refreshHz: Int(refreshHz)
        )

        let logicalWidth = Int32(max(1, Int((Double(target.pixelWidth) / target.scaleFactor).rounded())))

        if enabled && MVVirtualDisplayHandle.isSupported() {
            if let existing = handle,
               existing.applyWidth(
                   UInt32(target.pixelWidth),
                   height: UInt32(target.pixelHeight),
                   scale: target.scaleFactor,
                   refreshRate: Double(target.refreshHz)
               ) {
                let id = existing.displayID
                if id != kCGNullDirectDisplay {
                    _activeDisplayID = id
                    _isVirtual = true
                    _currentGeometry = target
                    promoteVirtualDisplayToMainLocked(id, virtualLogicalWidth: logicalWidth)
                    selectModeLocked(id, target: target)
                    return DisplayConfigurationResult(displayID: id, geometry: target, isVirtual: true)
                }
            }

            // Recreate handle if none exists or enlarging beyond prior descriptor bounds.
            handle?.invalidate()
            handle = nil

            if let created = MVVirtualDisplayHandle(
                width: UInt32(target.pixelWidth),
                height: UInt32(target.pixelHeight),
                scale: target.scaleFactor,
                refreshRate: Double(target.refreshHz),
                name: displayName
            ), created.displayID != kCGNullDirectDisplay {
                handle = created
                _activeDisplayID = created.displayID
                _isVirtual = true
                _currentGeometry = target
                promoteVirtualDisplayToMainLocked(created.displayID, virtualLogicalWidth: logicalWidth)
                selectModeLocked(created.displayID, target: target)
                return DisplayConfigurationResult(
                    displayID: created.displayID,
                    geometry: target,
                    isVirtual: true
                )
            }
        }

        // Fallback to physical main display.
        handle?.invalidate()
        handle = nil
        restoreOriginalDisplayLayoutLocked()
        let mainID = CGMainDisplayID()
        let fallbackGeometry = Self.readDisplayGeometry(displayID: mainID, fallbackRefreshHz: target.refreshHz)
        _activeDisplayID = mainID
        _isVirtual = false
        _currentGeometry = fallbackGeometry
        return DisplayConfigurationResult(displayID: mainID, geometry: fallbackGeometry, isVirtual: false)
    }

    public func teardown() {
        lock.lock()
        defer { lock.unlock() }
        handle?.invalidate()
        handle = nil
        restoreOriginalDisplayLayoutLocked()
        let mainID = CGMainDisplayID()
        _activeDisplayID = mainID
        _isVirtual = false
        _currentGeometry = Self.readDisplayGeometry(displayID: mainID, fallbackRefreshHz: 60)
    }

    /// Index of the mode with target's pixels, and of those the one nearest its
    /// scale, or nil when there is none.
    public static func modeIndex(
        for target: DisplayGeometry,
        in modes: [(width: Int, pixelWidth: Int, pixelHeight: Int)]
    ) -> Int? {
        let points = Double(target.pixelWidth) / target.scaleFactor
        return modes.indices
            .filter { modes[$0].pixelWidth == target.pixelWidth && modes[$0].pixelHeight == target.pixelHeight }
            .min { abs(Double(modes[$0].width) - points) < abs(Double(modes[$1].width) - points) }
    }

    /// Switches the display to the mode asked for. macOS remembers the last mode
    /// of a display by its serial number, which counts from 1 in each run of the
    /// host, and gives a new virtual display the mode an older one ended with:
    /// the picture then has black bars and the pointer is off.
    private func selectModeLocked(_ id: CGDirectDisplayID, target: DisplayGeometry) {
        let options = [kCGDisplayShowDuplicateLowResolutionModes: true] as CFDictionary
        guard let current = CGDisplayCopyDisplayMode(id),
              let modes = CGDisplayCopyAllDisplayModes(id, options) as? [CGDisplayMode],
              let index = Self.modeIndex(for: target, in: modes.map { ($0.width, $0.pixelWidth, $0.pixelHeight) })
        else { return }
        let want = modes[index]
        if current.pixelWidth == want.pixelWidth, current.pixelHeight == want.pixelHeight, current.width == want.width {
            return
        }
        let err = CGDisplaySetDisplayMode(id, want, nil)
        onLog?("Virtual display \(id) came up at \(current.pixelWidth)x\(current.pixelHeight); set to \(want.pixelWidth)x\(want.pixelHeight) (error \(err.rawValue))")
    }

    /// Pure display-arrangement helper: places the virtual display at origin (0, 0)
    /// so macOS promotes it to Main Display (bringing Menu Bar & Dock onto it), and
    /// positions existing displays cleanly beside it without overlap.
    public static func computeMainDisplayOrigins(
        virtualID: CGDirectDisplayID,
        virtualLogicalWidth: Int32,
        existingDisplays: [(id: CGDirectDisplayID, bounds: CGRect)]
    ) -> [CGDirectDisplayID: (x: Int32, y: Int32)] {
        var origins: [CGDirectDisplayID: (x: Int32, y: Int32)] = [virtualID: (0, 0)]
        var nextX: Int32 = max(1, virtualLogicalWidth)
        for item in existingDisplays where item.id != virtualID {
            origins[item.id] = (nextX, 0)
            let w = Int32(max(1, Int(item.bounds.width.rounded())))
            nextX &+= w
        }
        return origins
    }

    /// Makes the virtual display the Main Display, which brings the Menu Bar and
    /// Dock onto it. A new display reports itself online before this process may
    /// configure it: CGConfigureDisplayOrigin then fails with "Invalid display",
    /// and moving only the other displays would leave the old Main Display. So
    /// an attempt moves all or none, and is repeated until macOS reports the
    /// new Main Display.
    private func promoteVirtualDisplayToMainLocked(_ virtualID: CGDirectDisplayID, virtualLogicalWidth: Int32) {
        let deadline = Date().addingTimeInterval(1.5)
        var attempts = 0
        while CGMainDisplayID() != virtualID {
            guard Date() < deadline else {
                onLog?("Virtual display \(virtualID) did not become the Main Display after \(attempts) attempts; Menu Bar and Dock stay on display \(CGMainDisplayID())")
                return
            }
            if attempts > 0 {
                Thread.sleep(forTimeInterval: 0.05)
            }
            attempts += 1
            arrangeVirtualDisplayAsMainLocked(virtualID, virtualLogicalWidth: virtualLogicalWidth)
        }
        if attempts > 0 {
            onLog?("Virtual display \(virtualID) is the Main Display (attempts: \(attempts))")
        }
    }

    private func arrangeVirtualDisplayAsMainLocked(_ virtualID: CGDirectDisplayID, virtualLogicalWidth: Int32) {
        var displayCount: UInt32 = 0
        var activeIDs = [CGDirectDisplayID](repeating: 0, count: 16)
        guard CGGetActiveDisplayList(UInt32(activeIDs.count), &activeIDs, &displayCount) == .success else {
            return
        }
        let onlineIDs = Array(activeIDs.prefix(Int(displayCount)))
        if previousMainDisplayID == nil {
            previousMainDisplayID = CGMainDisplayID()
            savedDisplayOrigins.removeAll()
            for id in onlineIDs where id != virtualID {
                savedDisplayOrigins[id] = CGDisplayBounds(id).origin
            }
        }

        let origins = Self.computeMainDisplayOrigins(
            virtualID: virtualID,
            virtualLogicalWidth: virtualLogicalWidth,
            existingDisplays: onlineIDs.map { ($0, CGDisplayBounds($0)) }
        )

        var cfg: CGDisplayConfigRef?
        guard CGBeginDisplayConfiguration(&cfg) == .success, let cfg else { return }
        guard CGConfigureDisplayOrigin(cfg, virtualID, 0, 0) == .success else {
            // Completing, unlike canceling, refreshes this process's display list.
            CGCompleteDisplayConfiguration(cfg, .forSession)
            return
        }
        for (id, pt) in origins where id != virtualID {
            CGConfigureDisplayOrigin(cfg, id, pt.x, pt.y)
        }
        CGCompleteDisplayConfiguration(cfg, .forSession)
    }

    private func restoreOriginalDisplayLayoutLocked() {
        guard let prevMain = previousMainDisplayID else { return }
        let saved = savedDisplayOrigins
        previousMainDisplayID = nil
        savedDisplayOrigins.removeAll()

        guard CGDisplayIsOnline(prevMain) != 0 else { return }
        var cfg: CGDisplayConfigRef?
        guard CGBeginDisplayConfiguration(&cfg) == .success, let cfg else { return }
        CGConfigureDisplayOrigin(cfg, prevMain, 0, 0)
        for (id, origin) in saved where id != prevMain && CGDisplayIsOnline(id) != 0 {
            CGConfigureDisplayOrigin(cfg, id, Int32(origin.x.rounded()), Int32(origin.y.rounded()))
        }
        CGCompleteDisplayConfiguration(cfg, .forSession)
    }

    private static func readDisplayGeometry(displayID: CGDirectDisplayID, fallbackRefreshHz: Int) -> DisplayGeometry {
        let mode = CGDisplayCopyDisplayMode(displayID)
        let rawPixelW: Int
        let rawPixelH: Int
        if let mode, mode.pixelWidth > 0, mode.pixelHeight > 0 {
            rawPixelW = mode.pixelWidth
            rawPixelH = mode.pixelHeight
        } else {
            rawPixelW = Int(CGDisplayPixelsWide(displayID))
            rawPixelH = Int(CGDisplayPixelsHigh(displayID))
        }
        let pixelW = max(DisplayBounds.minWidth, rawPixelW & ~1)
        let pixelH = max(DisplayBounds.minHeight, rawPixelH & ~1)
        let logicalBounds = CGDisplayBounds(displayID)
        let scale: Int
        if logicalBounds.width > 0 {
            let ratio = Double(pixelW) / Double(logicalBounds.width)
            scale = min(max(Int((ratio * 1000.0).rounded()), DisplayBounds.minScaleMilli), DisplayBounds.maxScaleMilli)
        } else {
            scale = DisplayBounds.minScaleMilli
        }
        var hz = fallbackRefreshHz
        if let mode {
            let modeHz = Int(mode.refreshRate.rounded())
            if modeHz >= DisplayBounds.minRefreshHz && modeHz <= DisplayBounds.maxRefreshHz {
                hz = modeHz
            }
        }
        return DisplayGeometry(
            pixelWidth: min(pixelW, DisplayBounds.maxWidth),
            pixelHeight: min(pixelH, DisplayBounds.maxHeight),
            scaleMilli: scale,
            refreshHz: hz
        )
    }
}
