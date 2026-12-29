// SPDX-License-Identifier: GPL-2.0-or-later

import Foundation
import Security

#if canImport(CoreHID)
import CoreHID

@available(macOS 15.0, *)
private final class VirtualTouchDelegate: HIDVirtualDeviceDelegate, Sendable {
    func hidVirtualDevice(
        _ device: HIDVirtualDevice,
        receivedSetReportRequestOfType type: HIDReportType,
        id: HIDReportID?,
        data: Data
    ) throws {
        // Output/feature reports are unused for this virtual digitizer.
    }

    func hidVirtualDevice(
        _ device: HIDVirtualDevice,
        receivedGetReportRequestOfType type: HIDReportType,
        id: HIDReportID?,
        maxSize: Int
    ) throws -> Data {
        Data()
    }
}

@available(macOS 15.0, *)
private actor CoreHIDTouchBackend {
    private var device: HIDVirtualDevice?
    private let delegate = VirtualTouchDelegate()
    private let descriptor: Data
    private var consumerTask: Task<Void, Never>?
    private var streamContinuation: AsyncStream<Data>.Continuation?
    private var generation: UInt64 = 0

    init(descriptor: Data) {
        self.descriptor = descriptor
    }

    func activate() async -> AsyncStream<Data>.Continuation? {
        if device != nil, let streamContinuation {
            return streamContinuation
        }

        let myGen = generation
        let properties = HIDVirtualDevice.Properties(
            descriptor: descriptor,
            vendorID: 0x4D56,
            productID: 0x0002,
            product: "MyVNC Virtual Touch"
        )
        guard let created = HIDVirtualDevice(properties: properties) else {
            return nil
        }
        await created.activate(delegate: delegate)

        guard generation == myGen else {
            return nil
        }
        if device != nil, let streamContinuation {
            return streamContinuation
        }

        let (stream, continuation) = AsyncStream.makeStream(of: Data.self)
        device = created
        streamContinuation = continuation
        consumerTask = Task { [weak self] in
            for await report in stream {
                guard let self else { break }
                await self.dispatch(report: report)
            }
        }
        return continuation
    }

    private func dispatch(report: Data) async {
        guard let device else { return }
        do {
            try await device.dispatchInputReport(data: report, timestamp: SuspendingClock.now)
        } catch {
            // Drop failed report; subsequent reports continue in FIFO order.
        }
    }

    func deactivate() {
        generation &+= 1
        streamContinuation?.finish()
        streamContinuation = nil
        consumerTask?.cancel()
        consumerTask = nil
        device = nil
    }
}
#endif

/// Runtime-gated CoreHID multi-touch virtual digitizer bridge.
/// Activates only when compiled against CoreHID, running on macOS 15+, and signed
/// with the restricted `com.apple.developer.hid.virtual.device` entitlement.
public final class VirtualTouchController {
    public static let entitlementKey = "com.apple.developer.hid.virtual.device"
    public static let reportID: UInt8 = 0x01
    public static let maxContacts = 10
    public static let bytesPerContact = 8
    public static let reportSize = 1 + (maxContacts * bytesPerContact) + 1 // 82 bytes

    /// USB HID Multi-Touch Digitizer report descriptor (Usage Page 0x0D, Usage 0x04).
    public static let touchReportDescriptor: Data = {
        var bytes: [UInt8] = [
            0x05, 0x0D, // Usage Page (Digitizers)
            0x09, 0x04, // Usage (Touch Screen)
            0xA1, 0x01, // Collection (Application)
            0x85, reportID, // Report ID (1)
        ]
        for _ in 0..<maxContacts {
            bytes.append(contentsOf: [
                0x09, 0x22,       // Usage (Finger)
                0xA1, 0x02,       // Collection (Logical)
                0x09, 0x42,       //   Usage (Tip Switch)
                0x15, 0x00,       //   Logical Minimum (0)
                0x25, 0x01,       //   Logical Maximum (1)
                0x75, 0x01,       //   Report Size (1)
                0x95, 0x01,       //   Report Count (1)
                0x81, 0x02,       //   Input (Data,Var,Abs)
                0x95, 0x07,       //   Report Count (7 padding bits)
                0x81, 0x03,       //   Input (Const,Var,Abs)
                0x09, 0x51,       //   Usage (Contact Identifier)
                0x15, 0x00,       //   Logical Minimum (0)
                0x26, 0xFF, 0x00, //   Logical Maximum (255)
                0x75, 0x08,       //   Report Size (8)
                0x95, 0x01,       //   Report Count (1)
                0x81, 0x02,       //   Input (Data,Var,Abs)
                0x05, 0x01,       //   Usage Page (Generic Desktop)
                0x09, 0x30,       //   Usage (X)
                0x09, 0x31,       //   Usage (Y)
                0x15, 0x00,       //   Logical Minimum (0)
                0x26, 0xFF, 0x7F, //   Logical Maximum (32767)
                0x75, 0x10,       //   Report Size (16)
                0x95, 0x02,       //   Report Count (2)
                0x81, 0x02,       //   Input (Data,Var,Abs)
                0x05, 0x0D,       //   Usage Page (Digitizers)
                0x09, 0x30,       //   Usage (Tip Pressure)
                0x15, 0x00,       //   Logical Minimum (0)
                0x26, 0xFF, 0x03, //   Logical Maximum (1023)
                0x75, 0x10,       //   Report Size (16)
                0x95, 0x01,       //   Report Count (1)
                0x81, 0x02,       //   Input (Data,Var,Abs)
                0xC0,             // End Collection
            ])
        }
        bytes.append(contentsOf: [
            0x05, 0x0D,              // Usage Page (Digitizers)
            0x09, 0x54,              // Usage (Contact Count)
            0x15, 0x00,              // Logical Minimum (0)
            0x25, UInt8(maxContacts), // Logical Maximum (10)
            0x75, 0x08,              // Report Size (8)
            0x95, 0x01,              // Report Count (1)
            0x81, 0x02,              // Input (Data,Var,Abs)
            0xC0,                    // End Collection
        ])
        return Data(bytes)
    }()

    public let isAvailable: Bool
    private let lock = NSLock()
    private var backendBox: AnyObject?
    private var reportContinuation: AsyncStream<Data>.Continuation?
    private var lifecycleGeneration: UInt64 = 0

    public init() {
        #if canImport(CoreHID)
        if #available(macOS 15.0, *), Self.hasVirtualHIDEntitlement() {
            self.isAvailable = true
        } else {
            self.isAvailable = false
        }
        #else
        self.isAvailable = false
        #endif
    }

    deinit {
        deactivate()
    }

    /// Checks whether the current process carries `com.apple.developer.hid.virtual.device`.
    public static func hasVirtualHIDEntitlement() -> Bool {
        guard let task = SecTaskCreateFromSelf(nil) else {
            return false
        }
        guard let value = SecTaskCopyValueForEntitlement(task, entitlementKey as CFString, nil) else {
            return false
        }
        return (value as? Bool) == true
    }

    /// Encodes a `TouchEvent` into the fixed 82-byte HID input report matching `touchReportDescriptor`.
    public static func encodeTouchReport(_ event: TouchEvent) -> Data {
        var bytes = [UInt8](repeating: 0, count: reportSize)
        bytes[0] = reportID

        let count = min(event.contacts.count, maxContacts)
        for index in 0..<count {
            let contact = event.contacts[index]
            let base = 1 + index * bytesPerContact

            let tipDown: UInt8
            switch contact.phase {
            case .began, .moved, .stationary:
                tipDown = 1
            case .ended, .cancelled:
                tipDown = 0
            }

            let clampedX = min(max(Double(contact.x.isFinite ? contact.x : 0), 0.0), 1.0)
            let clampedY = min(max(Double(contact.y.isFinite ? contact.y : 0), 0.0), 1.0)
            let clampedP = min(max(Double(contact.pressure.isFinite ? contact.pressure : 0), 0.0), 1.0)

            let xVal = UInt16((clampedX * 32767.0).rounded())
            let yVal = UInt16((clampedY * 32767.0).rounded())
            let pVal = UInt16((clampedP * 1023.0).rounded())

            bytes[base] = tipDown
            bytes[base + 1] = UInt8(truncatingIfNeeded: contact.contactID)
            bytes[base + 2] = UInt8(xVal & 0xFF)
            bytes[base + 3] = UInt8((xVal >> 8) & 0xFF)
            bytes[base + 4] = UInt8(yVal & 0xFF)
            bytes[base + 5] = UInt8((yVal >> 8) & 0xFF)
            bytes[base + 6] = UInt8(pVal & 0xFF)
            bytes[base + 7] = UInt8((pVal >> 8) & 0xFF)
        }

        bytes[reportSize - 1] = UInt8(count)
        return Data(bytes)
    }

    @discardableResult
    public func activate() async -> Bool {
        guard isAvailable else { return false }
        #if canImport(CoreHID)
        if #available(macOS 15.0, *) {
            lock.lock()
            if reportContinuation != nil {
                lock.unlock()
                return true
            }
            let myGen = lifecycleGeneration
            let backend: CoreHIDTouchBackend
            if let existing = backendBox as? CoreHIDTouchBackend {
                backend = existing
            } else {
                backend = CoreHIDTouchBackend(descriptor: Self.touchReportDescriptor)
                backendBox = backend
            }
            lock.unlock()

            guard let continuation = await backend.activate() else {
                lock.lock()
                if lifecycleGeneration == myGen, (backendBox as? CoreHIDTouchBackend) === backend {
                    backendBox = nil
                }
                lock.unlock()
                return false
            }

            lock.lock()
            guard lifecycleGeneration == myGen else {
                lock.unlock()
                continuation.finish()
                await backend.deactivate()
                return false
            }
            reportContinuation = continuation
            lock.unlock()
            return true
        }
        #endif
        return false
    }

    public func send(_ event: TouchEvent) {
        guard isAvailable else { return }
        #if canImport(CoreHID)
        if #available(macOS 15.0, *) {
            lock.lock()
            let continuation = reportContinuation
            lock.unlock()
            guard let continuation else { return }
            let report = Self.encodeTouchReport(event)
            continuation.yield(report)
        }
        #endif
    }

    public func deactivate() {
        lock.lock()
        lifecycleGeneration &+= 1
        let continuation = reportContinuation
        reportContinuation = nil
        let box = backendBox
        backendBox = nil
        lock.unlock()

        continuation?.finish()

        #if canImport(CoreHID)
        if #available(macOS 15.0, *), let backend = box as? CoreHIDTouchBackend {
            Task {
                await backend.deactivate()
            }
        }
        #endif
    }
}
