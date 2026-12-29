// SPDX-License-Identifier: GPL-2.0-or-later

import Foundation
import ServiceManagement

// MARK: - Constants & XPC Contract

public enum LidAwakeConstants {
    public static let machServiceName = "simods.myvnc.power"
    public static let plistName = "simods.myvnc.power.plist"
    public static let supportDirectoryPath = "/Library/Application Support/simods.myvnc.power"
    public static let holdMarkerPath = "/Library/Application Support/simods.myvnc.power/held"

    public static let launchDaemonPlistXML = """
    <?xml version="1.0" encoding="UTF-8"?>
    <!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
    <plist version="1.0">
    <dict>
    \t<key>Label</key>
    \t<string>simods.myvnc.power</string>
    \t<key>BundleProgram</key>
    \t<string>Contents/Library/HelperTools/myvnc-power-helper</string>
    \t<key>MachServices</key>
    \t<dict>
    \t\t<key>simods.myvnc.power</key>
    \t\t<true/>
    \t</dict>
    \t<key>AssociatedBundleIdentifiers</key>
    \t<array>
    \t\t<string>simods.myvnc</string>
    \t</array>
    \t<key>RunAtLoad</key>
    \t<true/>
    \t<key>KeepAlive</key>
    \t<dict>
    \t\t<key>SuccessfulExit</key>
    \t\t<false/>
    \t</dict>
    \t<key>ProcessType</key>
    \t<string>Background</string>
    </dict>
    </plist>
    """
}

/// XPC protocol shared with the optional privileged `simods.myvnc.power` LaunchDaemon.
@objc public protocol LidAwakeHelperXPCProtocol {
    func beginHold(reply: @escaping (Bool, String?) -> Void)
    func endHold(reply: @escaping (Bool, String?) -> Void)
    func queryStatus(reply: @escaping (Bool, Bool) -> Void)
}

// MARK: - Pure Testable Helpers

/// Parses `pmset -g` output and returns the value of `SleepDisabled`, or `nil`
/// if the key is absent or unparseable.
public func parsePmsetSleepDisabled(_ output: String) -> Bool? {
    for rawLine in output.components(separatedBy: .newlines) {
        let line = rawLine.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !line.isEmpty else { continue }

        let lower = line.lowercased()
        guard lower.hasPrefix("sleepdisabled") else { continue }

        let remainder = line.dropFirst("SleepDisabled".count)
        let cleaned = remainder
            .trimmingCharacters(in: CharacterSet.whitespacesAndNewlines.union(CharacterSet(charactersIn: ":=")))
        guard let firstToken = cleaned.split(whereSeparator: { $0.isWhitespace }).first else {
            continue
        }
        switch firstToken.lowercased() {
        case "1", "true", "yes":
            return true
        case "0", "false", "no":
            return false
        default:
            return nil
        }
    }
    return nil
}

/// Decides whether startup crash recovery must restore `pmset disablesleep 0`.
///
/// Only returns `true` when MyVNC's own hold marker exists (never overriding a
/// user's manual `pmset disablesleep 1`), there are no active clients, and
/// `SleepDisabled` is currently enabled or unknown (`nil`).
public func shouldRestoreSleepOnStartup(
    markerExists: Bool,
    activeClients: Int = 0,
    sleepCurrentlyDisabled: Bool? = nil
) -> Bool {
    guard markerExists, activeClients <= 0 else {
        return false
    }
    return sleepCurrentlyDisabled ?? true
}

// MARK: - Crash-Safe Hold Marker Store

public struct HoldMarkerInfo: Equatable, Codable, Sendable {
    public let pid: Int32
    public let createdAtEpochSeconds: Int64

    public init(pid: Int32, createdAtEpochSeconds: Int64) {
        self.pid = pid
        self.createdAtEpochSeconds = createdAtEpochSeconds
    }
}

/// Manages the crash-safe hold marker file (`/Library/Application Support/simods.myvnc.power/held`
/// by default, or an injectable path in tests).
public struct HoldMarkerStore: Sendable {
    public let markerURL: URL

    public init(markerURL: URL = URL(fileURLWithPath: LidAwakeConstants.holdMarkerPath)) {
        self.markerURL = markerURL
    }

    public func exists() -> Bool {
        FileManager.default.fileExists(atPath: markerURL.path)
    }

    public func write(pid: Int32 = ProcessInfo.processInfo.processIdentifier, now: Date = Date()) throws {
        let dir = markerURL.deletingLastPathComponent()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let info = HoldMarkerInfo(
            pid: pid,
            createdAtEpochSeconds: Int64(now.timeIntervalSince1970.rounded())
        )
        let data = try JSONEncoder().encode(info)
        try data.write(to: markerURL, options: [.atomic])
    }

    public func readInfo() -> HoldMarkerInfo? {
        guard let data = try? Data(contentsOf: markerURL) else {
            return nil
        }
        return try? JSONDecoder().decode(HoldMarkerInfo.self, from: data)
    }

    public func remove() throws {
        let fm = FileManager.default
        guard fm.fileExists(atPath: markerURL.path) else { return }
        try fm.removeItem(at: markerURL)
    }
}

// MARK: - Status & Injectable Backends

public struct LidAwakeStatus: Equatable, Codable, Sendable {
    public let installed: Bool
    public let running: Bool
    public let holding: Bool
    public let usingFallback: Bool
    public let requiresApproval: Bool
    public let detail: String?

    public init(
        installed: Bool,
        running: Bool,
        holding: Bool,
        usingFallback: Bool,
        requiresApproval: Bool = false,
        detail: String? = nil
    ) {
        self.installed = installed
        self.running = running
        self.holding = holding
        self.usingFallback = usingFallback
        self.requiresApproval = requiresApproval
        self.detail = detail
    }
}

public protocol LidAwakeDaemonClient: AnyObject {
    var isInstalled: Bool { get }
    var requiresApproval: Bool { get }
    func beginHold() -> Result<Void, Error>
    func endHold() -> Result<Void, Error>
    func queryDaemonStatus() -> (running: Bool, holding: Bool)
    func registerDaemon() throws
    func unregisterDaemon() throws
}

public protocol LidAwakeFallbackHandler: AnyObject {
    var isActive: Bool { get }
    func beginFallbackHold()
    func endFallbackHold()
}

/// Default fallback using non-privileged IOKit user-idle power assertions.
public final class PowerAssertionLidAwakeFallback: LidAwakeFallbackHandler {
    private let manager: PowerAssertionManager

    public init(manager: PowerAssertionManager = PowerAssertionManager(reason: "MyVNC clamshell lid-awake fallback")) {
        self.manager = manager
    }

    public var isActive: Bool {
        manager.isActive
    }

    public func beginFallbackHold() {
        manager.beginSession()
    }

    public func endFallbackHold() {
        manager.endSession()
    }
}

public enum LidAwakeError: Error, Equatable, CustomStringConvertible {
    case daemonNotInstalled
    case xpcUnavailable(String)
    case helperRejected(String)
    case timedOut

    public var description: String {
        switch self {
        case .daemonNotInstalled:
            return "Privileged power helper daemon is not installed"
        case .xpcUnavailable(let reason):
            return "Privileged power helper XPC unavailable: \(reason)"
        case .helperRejected(let reason):
            return "Privileged power helper rejected request: \(reason)"
        case .timedOut:
            return "Timed out communicating with privileged power helper"
        }
    }
}

/// Live macOS `SMAppService.daemon` + privileged `NSXPCConnection` client for `simods.myvnc.power`.
public final class SMAppServiceLidAwakeClient: LidAwakeDaemonClient {
    private let lock = NSLock()
    private let plistName: String
    private let machServiceName: String
    private let timeoutSeconds: TimeInterval
    private var connection: NSXPCConnection?

    public init(
        plistName: String = LidAwakeConstants.plistName,
        machServiceName: String = LidAwakeConstants.machServiceName,
        timeoutSeconds: TimeInterval = 2.0
    ) {
        self.plistName = plistName
        self.machServiceName = machServiceName
        self.timeoutSeconds = max(0.25, timeoutSeconds)
    }

    deinit {
        invalidateConnection()
    }

    public var isInstalled: Bool {
        let status = SMAppService.daemon(plistName: plistName).status
        return status == .enabled || status == .requiresApproval
    }

    public var requiresApproval: Bool {
        SMAppService.daemon(plistName: plistName).status == .requiresApproval
    }

    public func registerDaemon() throws {
        try SMAppService.daemon(plistName: plistName).register()
    }

    public func unregisterDaemon() throws {
        invalidateConnection()
        try SMAppService.daemon(plistName: plistName).unregister()
    }

    public func beginHold() -> Result<Void, Error> {
        guard SMAppService.daemon(plistName: plistName).status == .enabled else {
            return .failure(LidAwakeError.daemonNotInstalled)
        }
        return invokeBooleanXPC { proxy, done in
            proxy.beginHold { ok, message in
                done(ok, message)
            }
        }
    }

    public func endHold() -> Result<Void, Error> {
        guard SMAppService.daemon(plistName: plistName).status == .enabled else {
            invalidateConnection()
            return .failure(LidAwakeError.daemonNotInstalled)
        }
        return invokeBooleanXPC { proxy, done in
            proxy.endHold { ok, message in
                done(ok, message)
            }
        }
    }

    public func queryDaemonStatus() -> (running: Bool, holding: Bool) {
        guard SMAppService.daemon(plistName: plistName).status == .enabled else {
            return (false, false)
        }
        let sem = DispatchSemaphore(value: 0)
        var outcome: (running: Bool, holding: Bool) = (false, false)
        let conn = ensureConnection()

        let proxy = conn.remoteObjectProxyWithErrorHandler { _ in
            sem.signal()
        } as? LidAwakeHelperXPCProtocol

        guard let proxy else {
            return (false, false)
        }

        proxy.queryStatus { isHolding, _ in
            outcome = (true, isHolding)
            sem.signal()
        }

        if sem.wait(timeout: .now() + timeoutSeconds) == .timedOut {
            return (false, false)
        }
        return outcome
    }

    private func invokeBooleanXPC(
        _ call: (LidAwakeHelperXPCProtocol, @escaping (Bool, String?) -> Void) -> Void
    ) -> Result<Void, Error> {
        let sem = DispatchSemaphore(value: 0)
        var result: Result<Void, Error> = .failure(LidAwakeError.timedOut)
        let conn = ensureConnection()

        let proxy = conn.remoteObjectProxyWithErrorHandler { error in
            result = .failure(LidAwakeError.xpcUnavailable(error.localizedDescription))
            sem.signal()
        } as? LidAwakeHelperXPCProtocol

        guard let proxy else {
            return .failure(LidAwakeError.xpcUnavailable("Could not obtain XPC proxy"))
        }

        call(proxy) { ok, message in
            if ok {
                result = .success(())
            } else {
                result = .failure(LidAwakeError.helperRejected(message ?? "unknown error"))
            }
            sem.signal()
        }

        if sem.wait(timeout: .now() + timeoutSeconds) == .timedOut {
            return .failure(LidAwakeError.timedOut)
        }
        return result
    }

    private func ensureConnection() -> NSXPCConnection {
        lock.lock()
        defer { lock.unlock() }
        if let existing = connection {
            return existing
        }
        let conn = NSXPCConnection(machServiceName: machServiceName, options: .privileged)
        conn.remoteObjectInterface = NSXPCInterface(with: LidAwakeHelperXPCProtocol.self)
        conn.invalidationHandler = { [weak self] in
            self?.clearConnection()
        }
        conn.resume()
        connection = conn
        return conn
    }

    private func clearConnection() {
        lock.lock()
        connection = nil
        lock.unlock()
    }

    private func invalidateConnection() {
        lock.lock()
        let old = connection
        connection = nil
        lock.unlock()
        old?.invalidate()
    }
}

// MARK: - LidAwakeManager

/// Manages clamshell lid-awake holds (`pmset disablesleep 1/0`) via the optional
/// privileged `simods.myvnc.power` LaunchDaemon, falling back gracefully to
/// standard IOKit power assertions when the daemon is not installed or unreachable.
public final class LidAwakeManager {
    private let lock = NSLock()
    private let daemonClient: LidAwakeDaemonClient
    private let fallback: LidAwakeFallbackHandler

    private var holdCount: Int = 0
    private var holdingViaDaemon: Bool = false
    private var holdingViaFallback: Bool = false
    private var lastDetail: String?

    public init(
        daemonClient: LidAwakeDaemonClient? = nil,
        fallback: LidAwakeFallbackHandler? = nil
    ) {
        self.daemonClient = daemonClient ?? SMAppServiceLidAwakeClient()
        self.fallback = fallback ?? PowerAssertionLidAwakeFallback()
    }

    deinit {
        endHold(force: true)
    }

    /// Acquires a clamshell lid-awake hold. Uses the privileged helper daemon when
    /// installed and reachable, and falls back gracefully to IOKit assertions otherwise.
    @discardableResult
    public func beginHold() -> LidAwakeStatus {
        lock.lock()
        defer { lock.unlock() }

        holdCount += 1
        if holdCount > 1 && (holdingViaDaemon || holdingViaFallback) {
            return currentStatusLocked()
        }

        if daemonClient.isInstalled && !daemonClient.requiresApproval {
            switch daemonClient.beginHold() {
            case .success:
                holdingViaDaemon = true
                holdingViaFallback = false
                lastDetail = nil
                return currentStatusLocked()
            case .failure(let error):
                holdingViaDaemon = false
                fallback.beginFallbackHold()
                holdingViaFallback = true
                lastDetail = "Daemon unavailable (\(error)); using IOKit fallback"
                return currentStatusLocked()
            }
        }

        holdingViaDaemon = false
        fallback.beginFallbackHold()
        holdingViaFallback = true
        lastDetail = daemonClient.requiresApproval
            ? "Power helper requires Login Items approval; using IOKit fallback"
            : "Power helper not installed; using IOKit fallback"
        return currentStatusLocked()
    }

    /// Releases a previously acquired lid-awake hold. Safe and idempotent when not holding.
    @discardableResult
    public func endHold() -> LidAwakeStatus {
        endHold(force: false)
    }

    @discardableResult
    private func endHold(force: Bool) -> LidAwakeStatus {
        lock.lock()
        defer { lock.unlock() }

        if !force {
            guard holdCount > 0 else {
                return currentStatusLocked()
            }
            holdCount -= 1
            guard holdCount == 0 else {
                return currentStatusLocked()
            }
        } else {
            holdCount = 0
        }

        if holdingViaDaemon {
            _ = daemonClient.endHold()
            holdingViaDaemon = false
        }
        if holdingViaFallback {
            fallback.endFallbackHold()
            holdingViaFallback = false
        }
        lastDetail = nil
        return currentStatusLocked()
    }

    /// Returns current installation, running, holding, and fallback status.
    public func status() -> LidAwakeStatus {
        lock.lock()
        defer { lock.unlock() }
        return currentStatusLocked()
    }

    /// Registers the optional privileged LaunchDaemon via `SMAppService.daemon`.
    public func installDaemon() throws {
        try daemonClient.registerDaemon()
    }

    /// Unregisters the optional privileged LaunchDaemon via `SMAppService.daemon`.
    public func uninstallDaemon() throws {
        _ = endHold(force: true)
        try daemonClient.unregisterDaemon()
    }

    private func currentStatusLocked() -> LidAwakeStatus {
        let installed = daemonClient.isInstalled
        let requiresApproval = daemonClient.requiresApproval
        let daemonState: (running: Bool, holding: Bool)
        if installed && !requiresApproval {
            daemonState = daemonClient.queryDaemonStatus()
        } else {
            daemonState = (false, false)
        }

        let isHolding = holdingViaDaemon || holdingViaFallback || daemonState.holding
        let isUsingFallback = holdingViaFallback || (!installed && isHolding)

        return LidAwakeStatus(
            installed: installed,
            running: daemonState.running,
            holding: isHolding,
            usingFallback: isUsingFallback,
            requiresApproval: requiresApproval,
            detail: lastDetail
        )
    }
}
