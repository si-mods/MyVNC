// SPDX-License-Identifier: GPL-2.0-or-later

import CoreGraphics
import Darwin
import Foundation
import IOKit
import IOKit.graphics

// MARK: - Display & System Snapshot Models

public struct DetectedDisplayInfo: Equatable, Hashable, Sendable {
    public let displayID: CGDirectDisplayID
    public let vendorNumber: UInt32
    public let modelNumber: UInt32
    public let serialNumber: UInt32
    public let isBuiltIn: Bool
    public let isOnline: Bool
    public let isActive: Bool
    public let productName: String
    public let ioRegistryClassName: String
    public let isVirtualHint: Bool

    public init(
        displayID: CGDirectDisplayID,
        vendorNumber: UInt32,
        modelNumber: UInt32 = 0,
        serialNumber: UInt32 = 0,
        isBuiltIn: Bool = false,
        isOnline: Bool = true,
        isActive: Bool = true,
        productName: String = "",
        ioRegistryClassName: String = "",
        isVirtualHint: Bool = false
    ) {
        self.displayID = displayID
        self.vendorNumber = vendorNumber
        self.modelNumber = modelNumber
        self.serialNumber = serialNumber
        self.isBuiltIn = isBuiltIn
        self.isOnline = isOnline
        self.isActive = isActive
        self.productName = productName
        self.ioRegistryClassName = ioRegistryClassName
        self.isVirtualHint = isVirtualHint
    }
}

public struct ScreenSharingConflictSnapshot: Equatable, Sendable {
    public let isHighPerformanceHoldingScreens: Bool
    public let screenSharingProcessActive: Bool
    public let appleVirtualDisplayIDs: [CGDirectDisplayID]
    public let allVirtualDisplayIDs: [CGDirectDisplayID]

    public init(
        isHighPerformanceHoldingScreens: Bool,
        screenSharingProcessActive: Bool,
        appleVirtualDisplayIDs: [CGDirectDisplayID],
        allVirtualDisplayIDs: [CGDirectDisplayID]
    ) {
        self.isHighPerformanceHoldingScreens = isHighPerformanceHoldingScreens
        self.screenSharingProcessActive = screenSharingProcessActive
        self.appleVirtualDisplayIDs = appleVirtualDisplayIDs
        self.allVirtualDisplayIDs = allVirtualDisplayIDs
    }
}

// MARK: - Injectable System Provider

public protocol ScreenSharingSystemProvider: Sendable {
    func activeDisplays() -> [DetectedDisplayInfo]
    func runningProcessNames() -> [String]
}

/// Live macOS provider using CoreGraphics (`CGGetActiveDisplayList`), IOKit display
/// registry metadata, and `libproc` (`proc_listallpids` / `proc_name`).
public struct SystemScreenSharingProvider: ScreenSharingSystemProvider {
    public init() {}

    public func activeDisplays() -> [DetectedDisplayInfo] {
        var count: UInt32 = 0
        guard CGGetActiveDisplayList(0, nil, &count) == .success, count > 0 else {
            return []
        }

        var ids = [CGDirectDisplayID](repeating: kCGNullDirectDisplay, count: Int(count))
        guard CGGetActiveDisplayList(count, &ids, &count) == .success else {
            return []
        }
        let activeIDs = Array(ids.prefix(Int(count)))
        let ioMetadata = Self.readIOKitDisplayMetadata()

        return activeIDs.map { id in
            let vendor = CGDisplayVendorNumber(id)
            let model = CGDisplayModelNumber(id)
            let serial = CGDisplaySerialNumber(id)
            let isBuiltIn = CGDisplayIsBuiltin(id) != 0
            let isOnline = CGDisplayIsOnline(id) != 0
            let isActive = CGDisplayIsActive(id) != 0

            let key = DisplayMatchKey(vendor: vendor, model: model, serial: serial)
            let meta = ioMetadata[key]
                ?? ioMetadata[DisplayMatchKey(vendor: vendor, model: model, serial: 0)]

            return DetectedDisplayInfo(
                displayID: id,
                vendorNumber: vendor,
                modelNumber: model,
                serialNumber: serial,
                isBuiltIn: isBuiltIn,
                isOnline: isOnline,
                isActive: isActive,
                productName: meta?.productName ?? "",
                ioRegistryClassName: meta?.className ?? "",
                isVirtualHint: meta?.isVirtual ?? false
            )
        }
    }

    public func runningProcessNames() -> [String] {
        let estimatedCount = proc_listallpids(nil, 0)
        guard estimatedCount > 0 else { return [] }

        let capacity = Int(estimatedCount) + 64
        var pids = [pid_t](repeating: 0, count: capacity)
        let bytes = proc_listallpids(&pids, Int32(capacity * MemoryLayout<pid_t>.stride))
        guard bytes > 0 else { return [] }

        let actualCount = Int(bytes) / MemoryLayout<pid_t>.stride
        var names: [String] = []
        names.reserveCapacity(actualCount)

        var nameBuf = [CChar](repeating: 0, count: 256)
        for i in 0..<actualCount {
            let pid = pids[i]
            guard pid > 0 else { continue }
            let len = proc_name(pid, &nameBuf, UInt32(nameBuf.count))
            if len > 0 {
                let name = String(cString: nameBuf)
                if !name.isEmpty {
                    names.append(name)
                }
            }
        }
        return names
    }

    private struct DisplayMatchKey: Hashable {
        let vendor: UInt32
        let model: UInt32
        let serial: UInt32
    }

    private struct IODisplayMeta {
        let productName: String
        let className: String
        let isVirtual: Bool
    }

    private static func readIOKitDisplayMetadata() -> [DisplayMatchKey: IODisplayMeta] {
        var result: [DisplayMatchKey: IODisplayMeta] = [:]

        let matchingClasses = ["IODisplayConnect", "AppleCLCD2", "IOMobileFramebufferShim"]
        for className in matchingClasses {
            var iterator: io_iterator_t = 0
            let kr = IOServiceGetMatchingServices(
                kIOMainPortDefault,
                IOServiceMatching(className),
                &iterator
            )
            guard kr == KERN_SUCCESS else { continue }
            defer { IOObjectRelease(iterator) }

            var service = IOIteratorNext(iterator)
            while service != 0 {
                defer {
                    IOObjectRelease(service)
                    service = IOIteratorNext(iterator)
                }

                var propsRef: Unmanaged<CFMutableDictionary>?
                guard IORegistryEntryCreateCFProperties(service, &propsRef, kCFAllocatorDefault, 0) == KERN_SUCCESS,
                      let dict = propsRef?.takeRetainedValue() as? [String: Any] else {
                    continue
                }

                let displayAttrs = (dict["DisplayAttributes"] as? [String: Any])
                let productAttrs = (displayAttrs?["ProductAttributes"] as? [String: Any])

                let vendor = uint32Value(dict["DisplayVendorID"])
                    ?? uint32Value(productAttrs?["LegacyManufacturerID"])
                    ?? 0
                let model = uint32Value(dict["DisplayProductID"])
                    ?? uint32Value(productAttrs?["ProductID"])
                    ?? 0
                let serial = uint32Value(dict["DisplaySerialNumber"])
                    ?? uint32Value(productAttrs?["SerialNumber"])
                    ?? 0

                let productName = extractProductName(from: dict, productAttrs: productAttrs)
                let entryClass = ioClassName(for: service) ?? className
                let isVirtual = boolValue(dict["DisplayIsVirtual"])
                    || boolValue(dict["VirtualDisplay"])
                    || entryClass.localizedCaseInsensitiveContains("virtual")
                    || productName.localizedCaseInsensitiveContains("virtual display")

                let meta = IODisplayMeta(
                    productName: productName,
                    className: entryClass,
                    isVirtual: isVirtual
                )

                if vendor != 0 || model != 0 || !productName.isEmpty {
                    result[DisplayMatchKey(vendor: vendor, model: model, serial: serial)] = meta
                    let fallbackKey = DisplayMatchKey(vendor: vendor, model: model, serial: 0)
                    if result[fallbackKey] == nil {
                        result[fallbackKey] = meta
                    }
                }
            }
        }
        return result
    }

    private static func ioClassName(for object: io_object_t) -> String? {
        var buf = [CChar](repeating: 0, count: 128)
        guard IOObjectGetClass(object, &buf) == KERN_SUCCESS else { return nil }
        return String(cString: buf)
    }

    private static func extractProductName(from dict: [String: Any], productAttrs: [String: Any]?) -> String {
        if let name = productAttrs?["ProductName"] as? String, !name.isEmpty {
            return name
        }
        if let localized = dict["DisplayProductName"] as? [String: String] {
            if let en = localized["en_US"], !en.isEmpty { return en }
            if let first = localized.values.first(where: { !$0.isEmpty }) { return first }
        }
        if let direct = dict["DisplayProductName"] as? String, !direct.isEmpty {
            return direct
        }
        return ""
    }

    private static func uint32Value(_ value: Any?) -> UInt32? {
        if let n = value as? NSNumber {
            return n.uint32Value
        }
        return nil
    }

    private static func boolValue(_ value: Any?) -> Bool {
        if let b = value as? Bool { return b }
        if let n = value as? NSNumber { return n.boolValue }
        return false
    }
}

// MARK: - ScreenSharingDetector

/// Detects whether Apple Screen Sharing High Performance (virtual display mode)
/// is currently holding the Mac's screens, and identifies active virtual displays.
public final class ScreenSharingDetector: Sendable {
    /// Vendor ID assigned by MyVNC's own `CGVirtualDisplayBridge` (`"MV"`).
    public static let myVNCVendorID: UInt32 = 0x4D56
    /// Apple display vendor ID (`0x0610`).
    public static let appleVendorID: UInt32 = 0x0610
    /// CoreGraphics "unknown" vendor FourCC (`"unkn"`).
    public static let unknownVendorID: UInt32 = 0x756E6B6E

    private static let screenSharingProcessNames: Set<String> = [
        "screensharingd",
        "screensharingagent",
    ]

    private let provider: ScreenSharingSystemProvider

    public init(provider: ScreenSharingSystemProvider = SystemScreenSharingProvider()) {
        self.provider = provider
    }

    /// Returns `true` when Apple Screen Sharing High Performance appears to be
    /// actively holding the Mac's screens via a virtual display.
    ///
    /// Pass `ownVirtualDisplayIDs` to guarantee MyVNC's own virtual displays are
    /// never misclassified even if macOS alters display metadata.
    public func isHighPerformanceHoldingScreens(
        ownVirtualDisplayIDs: Set<CGDirectDisplayID> = []
    ) -> Bool {
        snapshot(ownVirtualDisplayIDs: ownVirtualDisplayIDs).isHighPerformanceHoldingScreens
    }

    /// Returns IDs of all currently active virtual displays (including both
    /// Apple Screen Sharing virtual displays and MyVNC/other virtual displays).
    public func activeVirtualDisplayIDs() -> [CGDirectDisplayID] {
        provider.activeDisplays()
            .filter { $0.isActive && Self.isVirtualDisplay($0) }
            .map(\.displayID)
    }

    /// Returns a full diagnostic snapshot of active virtual displays and Screen Sharing conflict state.
    public func snapshot(
        ownVirtualDisplayIDs: Set<CGDirectDisplayID> = []
    ) -> ScreenSharingConflictSnapshot {
        let displays = provider.activeDisplays().filter(\.isActive)
        let processes = provider.runningProcessNames()

        let screenSharingActive = Self.hasActiveScreenSharingProcess(processes)
        let allVirtual = displays
            .filter { ownVirtualDisplayIDs.contains($0.displayID) || Self.isVirtualDisplay($0) }
            .map(\.displayID)

        let appleVirtual = displays
            .filter {
                !ownVirtualDisplayIDs.contains($0.displayID)
                    && Self.isAppleScreenSharingVirtualDisplay($0)
            }
            .map(\.displayID)

        return ScreenSharingConflictSnapshot(
            isHighPerformanceHoldingScreens: screenSharingActive && !appleVirtual.isEmpty,
            screenSharingProcessActive: screenSharingActive,
            appleVirtualDisplayIDs: appleVirtual,
            allVirtualDisplayIDs: allVirtual
        )
    }

    // MARK: - Pure Heuristics

    public static func hasActiveScreenSharingProcess(_ processNames: [String]) -> Bool {
        for raw in processNames {
            let normalized = URL(fileURLWithPath: raw).lastPathComponent.lowercased()
            if screenSharingProcessNames.contains(normalized) {
                return true
            }
        }
        return false
    }

    public static func isMyVNCVirtualDisplay(_ display: DetectedDisplayInfo) -> Bool {
        if display.isBuiltIn { return false }
        if display.vendorNumber == myVNCVendorID { return true }
        if display.productName.localizedCaseInsensitiveContains("myvnc") { return true }
        return false
    }

    public static func isSidecarDisplay(_ display: DetectedDisplayInfo) -> Bool {
        display.productName.localizedCaseInsensitiveContains("sidecar")
            || display.ioRegistryClassName.localizedCaseInsensitiveContains("sidecar")
    }

    public static func isVirtualDisplay(_ display: DetectedDisplayInfo) -> Bool {
        if display.isBuiltIn { return false }
        if isMyVNCVirtualDisplay(display) { return true }
        if display.isVirtualHint { return true }

        let lowerName = display.productName.lowercased()
        if lowerName.contains("virtual display")
            || lowerName.contains("screen sharing")
            || lowerName.contains("airplay")
            || lowerName.contains("sidecar") {
            return true
        }

        let lowerClass = display.ioRegistryClassName.lowercased()
        if lowerClass.contains("virtualdisplay") || lowerClass.contains("screensharing") {
            return true
        }

        if display.vendorNumber == unknownVendorID || display.vendorNumber == 0 {
            return true
        }

        return false
    }

    public static func isAppleScreenSharingVirtualDisplay(_ display: DetectedDisplayInfo) -> Bool {
        if display.isBuiltIn { return false }
        if isMyVNCVirtualDisplay(display) { return false }
        if isSidecarDisplay(display) { return false }

        let lowerName = display.productName.lowercased()
        let lowerClass = display.ioRegistryClassName.lowercased()

        // Explicitly named Screen Sharing or Apple Virtual Display.
        if lowerName.contains("screen sharing")
            || lowerName == "virtual display"
            || lowerName.contains("apple virtual display")
            || lowerClass.contains("screensharing") {
            return true
        }

        // Apple vendor or synthetic/unknown vendor paired with a virtual display indicator.
        let isAppleOrSyntheticVendor =
            display.vendorNumber == appleVendorID
            || display.vendorNumber == unknownVendorID
            || display.vendorNumber == 0

        if isAppleOrSyntheticVendor && (display.isVirtualHint || lowerClass.contains("virtualdisplay")) {
            return true
        }

        return false
    }
}
