// SPDX-License-Identifier: GPL-2.0-or-later

import AppKit
import ApplicationServices
import CoreGraphics
import CryptoKit
import Foundation

public struct SavedWindowFrame: Codable, Equatable, Sendable {
    public let origin: CGPoint
    public let size: CGSize

    public init(origin: CGPoint, size: CGSize) {
        self.origin = origin
        self.size = size
    }

    public var rect: CGRect {
        CGRect(origin: origin, size: size)
    }
}

/// A window of a running app. Titles can be private and go to the disk, so only
/// a digest is kept.
struct WindowKey: Codable, Hashable {
    let pid: pid_t
    let launched: Date? // tells a later app with the same pid
    let title: String // digest, empty for a window without one
    let index: Int

    init(pid: pid_t, launched: Date?, title: String, index: Int) {
        self.pid = pid
        self.launched = launched
        self.title = Self.digest(title)
        self.index = index
    }

    static func digest(_ title: String) -> String {
        title.isEmpty ? "" : SHA256.hash(data: Data(title.utf8)).map { String(format: "%02x", $0) }.joined()
    }
}

/// The moved windows on disk, for a host that ends before it puts them back.
struct WindowStore {
    private struct Entry: Codable { let key: WindowKey, frame: SavedWindowFrame }

    let url: URL

    func load() -> [WindowKey: SavedWindowFrame] {
        guard let data = try? Data(contentsOf: url),
              let entries = try? JSONDecoder().decode([Entry].self, from: data) else { return [:] }
        return Dictionary(entries.map { ($0.key, $0.frame) }, uniquingKeysWith: { first, _ in first })
    }

    func save(_ frames: [WindowKey: SavedWindowFrame]) {
        guard !frames.isEmpty else {
            try? FileManager.default.removeItem(at: url)
            return
        }
        guard let data = try? JSONEncoder().encode(frames.map { Entry(key: $0.key, frame: $0.value) }) else { return }
        try? FileManager.default.createDirectory(at: url.deletingLastPathComponent(), withIntermediateDirectories: true)
        try? data.write(to: url, options: .atomic)
        try? FileManager.default.setAttributes([.posixPermissions: 0o600], ofItemAtPath: url.path)
    }
}

/// Gathers regular application windows from other monitors onto the virtual display
/// and restores their original frames on demand or on disconnect.
public final class WindowGatherer {
    private let lock = NSLock()
    private var savedFrames: [WindowKey: SavedWindowFrame] = [:]

    private let store: WindowStore?

    /// `storeURL` keeps the frames for a host that ends before `restore`.
    public init(storeURL: URL? = nil) {
        store = storeURL.map(WindowStore.init)
    }

    /// Puts back the windows that an earlier host left moved. Returns nil when
    /// there are none.
    public func restoreLeftovers() -> GatherResult? {
        guard let left = store?.load(), !left.isEmpty else { return nil }
        lock.lock()
        savedFrames.merge(left) { current, _ in current }
        lock.unlock()
        return restore()
    }

    /// Pure check: true when a window's center lies outside the target display bounds.
    public static func isOutsideDisplay(window: CGRect, targetDisplay: CGRect) -> Bool {
        let center = CGPoint(x: window.midX, y: window.midY)
        return !targetDisplay.contains(center)
    }

    /// Pure geometry helper clamping a window's size and origin so it fits completely
    /// inside `targetDisplay`. Windows already fully contained are returned unchanged.
    public static func fitWindowRect(window: CGRect, targetDisplay: CGRect) -> CGRect {
        guard targetDisplay.width > 0 && targetDisplay.height > 0 else {
            return window
        }
        if targetDisplay.contains(window) {
            return window
        }

        let newWidth = min(max(window.width, 1), targetDisplay.width)
        let newHeight = min(max(window.height, 1), targetDisplay.height)

        let maxOriginX = targetDisplay.maxX - newWidth
        let maxOriginY = targetDisplay.maxY - newHeight
        let newX = min(max(window.origin.x, targetDisplay.minX), maxOriginX)
        let newY = min(max(window.origin.y, targetDisplay.minY), maxOriginY)

        return CGRect(x: newX, y: newY, width: newWidth, height: newHeight)
    }

    public var hasSavedFrames: Bool {
        lock.lock()
        defer { lock.unlock() }
        return !savedFrames.isEmpty
    }

    public func gather(targetDisplayID: CGDirectDisplayID, isVirtualDisplay: Bool) -> GatherResult {
        guard AXIsProcessTrusted() else {
            return GatherResult(moved: 0, restored: 0, status: .noAXPermission)
        }
        guard isVirtualDisplay else {
            return GatherResult(moved: 0, restored: 0, status: .noVirtualDisplay)
        }

        let targetBounds = CGDisplayBounds(targetDisplayID)
        guard targetBounds.width > 0 && targetBounds.height > 0 else {
            return GatherResult(moved: 0, restored: 0, status: .noVirtualDisplay)
        }

        let selfPID = getpid()
        let apps = NSWorkspace.shared.runningApplications.filter {
            $0.activationPolicy == .regular && $0.processIdentifier != selfPID && !$0.isTerminated
        }

        var movedCount: Int = 0
        var moves: [(AXUIElement, CGRect)] = []
        lock.lock()
        defer { lock.unlock() }

        for app in apps {
            let pid = app.processIdentifier
            let appElement = AXUIElementCreateApplication(pid)
            let windows = copyWindows(from: appElement)

            for (index, windowEl) in windows.enumerated() {
                if isMinimized(windowEl) || !isStandardWindow(windowEl) {
                    continue
                }
                guard let currentRect = readWindowRect(windowEl),
                      currentRect.width >= 20,
                      currentRect.height >= 20 else {
                    continue
                }
                guard Self.isOutsideDisplay(window: currentRect, targetDisplay: targetBounds) else {
                    continue
                }

                let title = copyStringAttribute(windowEl, attribute: kAXTitleAttribute as CFString) ?? ""
                let key = WindowKey(pid: pid, launched: app.launchDate, title: title, index: index)
                if savedFrames[key] == nil {
                    savedFrames[key] = SavedWindowFrame(origin: currentRect.origin, size: currentRect.size)
                }

                moves.append((windowEl, Self.fitWindowRect(window: currentRect, targetDisplay: targetBounds)))
            }
        }
        store?.save(savedFrames) // before they move
        for (window, rect) in moves where applyWindowRect(window, rect: rect) { movedCount += 1 }

        return GatherResult(moved: UInt16(clamping: movedCount), restored: 0, status: .ok)
    }

    public func restore() -> GatherResult {
        guard AXIsProcessTrusted() else {
            return GatherResult(moved: 0, restored: 0, status: .noAXPermission)
        }

        lock.lock()
        let snapshot = savedFrames
        savedFrames.removeAll()
        lock.unlock()
        defer { store?.save([:]) }

        guard !snapshot.isEmpty else {
            return GatherResult(moved: 0, restored: 0, status: .ok)
        }

        var byPID: [pid_t: [(WindowKey, SavedWindowFrame)]] = [:]
        for (key, frame) in snapshot {
            guard NSRunningApplication(processIdentifier: key.pid)?.launchDate == key.launched else { continue }
            byPID[key.pid, default: []].append((key, frame))
        }

        var restoredCount = 0
        for (pid, entries) in byPID {
            let appElement = AXUIElementCreateApplication(pid)
            let windows = copyWindows(from: appElement)
            guard !windows.isEmpty else { continue }

            for (key, saved) in entries {
                let candidate: AXUIElement?
                if !key.title.isEmpty,
                   let byTitle = windows.first(where: {
                       WindowKey.digest(copyStringAttribute($0, attribute: kAXTitleAttribute as CFString) ?? "") == key.title
                   }) {
                    candidate = byTitle
                } else if key.index >= 0 && key.index < windows.count {
                    candidate = windows[key.index]
                } else {
                    candidate = nil
                }

                guard let windowEl = candidate else { continue }
                if applyWindowRect(windowEl, rect: saved.rect) {
                    restoredCount += 1
                }
            }
        }

        return GatherResult(moved: 0, restored: UInt16(clamping: restoredCount), status: .ok)
    }

    // MARK: - Accessibility Helpers

    private func copyWindows(from appElement: AXUIElement) -> [AXUIElement] {
        var value: CFTypeRef?
        let err = AXUIElementCopyAttributeValue(appElement, kAXWindowsAttribute as CFString, &value)
        guard err == .success, let array = value as? [AnyObject] else {
            return []
        }
        return array.compactMap { item in
            let ref = item as CFTypeRef
            guard CFGetTypeID(ref) == AXUIElementGetTypeID() else { return nil }
            return unsafeBitCast(item, to: AXUIElement.self)
        }
    }

    private func copyStringAttribute(_ element: AXUIElement, attribute: CFString) -> String? {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(element, attribute, &value) == .success else {
            return nil
        }
        return value as? String
    }

    private func isMinimized(_ element: AXUIElement) -> Bool {
        var value: CFTypeRef?
        guard AXUIElementCopyAttributeValue(element, kAXMinimizedAttribute as CFString, &value) == .success else {
            return false
        }
        return (value as? Bool) ?? false
    }

    private func isStandardWindow(_ element: AXUIElement) -> Bool {
        guard let subrole = copyStringAttribute(element, attribute: kAXSubroleAttribute as CFString) else {
            return true
        }
        return subrole == (kAXStandardWindowSubrole as String)
    }

    private func readWindowRect(_ element: AXUIElement) -> CGRect? {
        var posRef: CFTypeRef?
        var sizeRef: CFTypeRef?
        guard AXUIElementCopyAttributeValue(element, kAXPositionAttribute as CFString, &posRef) == .success,
              AXUIElementCopyAttributeValue(element, kAXSizeAttribute as CFString, &sizeRef) == .success,
              let posVal = posRef,
              let sizeVal = sizeRef,
              CFGetTypeID(posVal) == AXValueGetTypeID(),
              CFGetTypeID(sizeVal) == AXValueGetTypeID() else {
            return nil
        }
        let posAX = unsafeBitCast(posVal, to: AXValue.self)
        let sizeAX = unsafeBitCast(sizeVal, to: AXValue.self)
        var origin = CGPoint.zero
        var size = CGSize.zero
        guard AXValueGetValue(posAX, .cgPoint, &origin),
              AXValueGetValue(sizeAX, .cgSize, &size) else {
            return nil
        }
        return CGRect(origin: origin, size: size)
    }

    private func applyWindowRect(_ element: AXUIElement, rect: CGRect) -> Bool {
        var origin = rect.origin
        var size = rect.size
        guard let posAX = AXValueCreate(.cgPoint, &origin),
              let sizeAX = AXValueCreate(.cgSize, &size) else {
            return false
        }
        // Apply position, size, then position again so macOS display bounds clamping settles cleanly.
        let p1 = AXUIElementSetAttributeValue(element, kAXPositionAttribute as CFString, posAX)
        let s1 = AXUIElementSetAttributeValue(element, kAXSizeAttribute as CFString, sizeAX)
        _ = AXUIElementSetAttributeValue(element, kAXPositionAttribute as CFString, posAX)
        return p1 == .success || s1 == .success
    }
}
