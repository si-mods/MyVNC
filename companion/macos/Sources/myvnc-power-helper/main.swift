// SPDX-License-Identifier: GPL-2.0-or-later

import Darwin
import Foundation

// Standalone privileged LaunchDaemon executable (`simods.myvnc.power`) for
// clamshell lid-awake management (`pmset -a disablesleep 1/0`) with crash-safe
// hold marker persistence and startup recovery.
//
// Zero external package dependencies so it compiles both standalone with `swiftc`
// and as a minimal SwiftPM executable target suitable for root execution.

private enum HelperConstants {
    static let machServiceName = "simods.myvnc.power"
    static let supportDirectoryPath = "/Library/Application Support/simods.myvnc.power"
    static let holdMarkerPath = "/Library/Application Support/simods.myvnc.power/held"
    static let pmsetExecutablePath = "/usr/bin/pmset"

    static let launchDaemonPlistXML = """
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

/// XPC contract matching `LidAwakeHelperXPCProtocol` in `MyVNCHostCore`.
@objc protocol LidAwakeHelperXPCProtocol {
    func beginHold(reply: @escaping (Bool, String?) -> Void)
    func endHold(reply: @escaping (Bool, String?) -> Void)
    func queryStatus(reply: @escaping (Bool, Bool) -> Void)
}

private func logStderr(_ message: String) {
    if let data = ("[myvnc-power-helper] \(message)\n").data(using: .utf8) {
        FileHandle.standardError.write(data)
    }
}

private func parsePmsetSleepDisabled(_ output: String) -> Bool? {
    for rawLine in output.components(separatedBy: .newlines) {
        let line = rawLine.trimmingCharacters(in: .whitespacesAndNewlines)
        guard !line.isEmpty else { continue }
        guard line.lowercased().hasPrefix("sleepdisabled") else { continue }
        let remainder = line.dropFirst("SleepDisabled".count)
        let cleaned = remainder
            .trimmingCharacters(in: CharacterSet.whitespacesAndNewlines.union(CharacterSet(charactersIn: ":=")))
        guard let token = cleaned.split(whereSeparator: { $0.isWhitespace }).first else { continue }
        switch token.lowercased() {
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

private func runPmset(arguments: [String]) -> (exitCode: Int32, stdout: String, stderr: String) {
    let process = Process()
    process.executableURL = URL(fileURLWithPath: HelperConstants.pmsetExecutablePath)
    process.arguments = arguments

    let outPipe = Pipe()
    let errPipe = Pipe()
    process.standardOutput = outPipe
    process.standardError = errPipe

    do {
        try process.run()
        process.waitUntilExit()
    } catch {
        return (-1, "", error.localizedDescription)
    }

    let outData = outPipe.fileHandleForReading.readDataToEndOfFile()
    let errData = errPipe.fileHandleForReading.readDataToEndOfFile()
    return (
        process.terminationStatus,
        String(data: outData, encoding: .utf8) ?? "",
        String(data: errData, encoding: .utf8) ?? ""
    )
}

private final class PowerHoldController {
    private let lock = NSLock()
    private let markerURL: URL
    private var activeHolders: Set<UUID> = []

    init(markerURL: URL = URL(fileURLWithPath: HelperConstants.holdMarkerPath)) {
        self.markerURL = markerURL
    }

    /// Startup crash recovery: if a stale hold marker exists and there are no
    /// active clients, restore `pmset -a disablesleep 0` and remove the marker.
    func recoverStaleHoldOnStartup() {
        lock.lock()
        defer { lock.unlock() }

        guard activeHolders.isEmpty else { return }
        guard FileManager.default.fileExists(atPath: markerURL.path) else { return }

        logStderr("Found stale hold marker at \(markerURL.path) on startup; restoring sleep.")
        let current = querySleepDisabledLocked()
        if current ?? true {
            let res = runPmset(arguments: ["-a", "disablesleep", "0"])
            if res.exitCode != 0 {
                logStderr("Warning: pmset -a disablesleep 0 failed (status \(res.exitCode)): \(res.stderr)")
            }
        }
        removeMarkerLocked()
    }

    func beginHold(clientID: UUID) -> (Bool, String?) {
        lock.lock()
        defer { lock.unlock() }

        let wasEmpty = activeHolders.isEmpty
        activeHolders.insert(clientID)
        guard wasEmpty else {
            return (true, nil)
        }

        do {
            try writeMarkerLocked()
        } catch {
            activeHolders.remove(clientID)
            return (false, "Failed to write hold marker: \(error.localizedDescription)")
        }

        let res = runPmset(arguments: ["-a", "disablesleep", "1"])
        if res.exitCode != 0 {
            activeHolders.remove(clientID)
            removeMarkerLocked()
            return (false, "pmset disablesleep 1 failed (\(res.exitCode)): \(res.stderr.trimmingCharacters(in: .whitespacesAndNewlines))")
        }
        return (true, nil)
    }

    func endHold(clientID: UUID) -> (Bool, String?) {
        lock.lock()
        defer { lock.unlock() }

        guard activeHolders.remove(clientID) != nil else {
            return (true, nil)
        }
        guard activeHolders.isEmpty else {
            return (true, nil)
        }

        let res = runPmset(arguments: ["-a", "disablesleep", "0"])
        removeMarkerLocked()
        if res.exitCode != 0 {
            return (false, "pmset disablesleep 0 failed (\(res.exitCode)): \(res.stderr.trimmingCharacters(in: .whitespacesAndNewlines))")
        }
        return (true, nil)
    }

    func releaseAllOnShutdown() {
        lock.lock()
        defer { lock.unlock() }

        let hadHold = !activeHolders.isEmpty || FileManager.default.fileExists(atPath: markerURL.path)
        activeHolders.removeAll()
        guard hadHold else { return }

        let res = runPmset(arguments: ["-a", "disablesleep", "0"])
        if res.exitCode != 0 {
            logStderr("Warning: shutdown pmset disablesleep 0 failed (\(res.exitCode)): \(res.stderr)")
        }
        removeMarkerLocked()
    }

    func queryStatus() -> (holding: Bool, sleepDisabled: Bool) {
        lock.lock()
        defer { lock.unlock() }
        let holding = !activeHolders.isEmpty
        let sleepDisabled = querySleepDisabledLocked() ?? holding
        return (holding, sleepDisabled)
    }

    private func querySleepDisabledLocked() -> Bool? {
        let res = runPmset(arguments: ["-g"])
        guard res.exitCode == 0 else { return nil }
        return parsePmsetSleepDisabled(res.stdout)
    }

    private func writeMarkerLocked() throws {
        let dir = markerURL.deletingLastPathComponent()
        try FileManager.default.createDirectory(at: dir, withIntermediateDirectories: true)
        let payload: [String: Any] = [
            "pid": Int(ProcessInfo.processInfo.processIdentifier),
            "createdAtEpochSeconds": Int64(Date().timeIntervalSince1970.rounded()),
        ]
        let data = try JSONSerialization.data(withJSONObject: payload, options: [.sortedKeys])
        try data.write(to: markerURL, options: [.atomic])
    }

    private func removeMarkerLocked() {
        try? FileManager.default.removeItem(at: markerURL)
    }
}

private final class ClientProxy: NSObject, LidAwakeHelperXPCProtocol {
    let clientID = UUID()
    private let controller: PowerHoldController

    init(controller: PowerHoldController) {
        self.controller = controller
    }

    func beginHold(reply: @escaping (Bool, String?) -> Void) {
        let (ok, err) = controller.beginHold(clientID: clientID)
        reply(ok, err)
    }

    func endHold(reply: @escaping (Bool, String?) -> Void) {
        let (ok, err) = controller.endHold(clientID: clientID)
        reply(ok, err)
    }

    func queryStatus(reply: @escaping (Bool, Bool) -> Void) {
        let status = controller.queryStatus()
        reply(status.holding, status.sleepDisabled)
    }

    func handleDisconnect() {
        _ = controller.endHold(clientID: clientID)
    }
}

private final class HelperListenerDelegate: NSObject, NSXPCListenerDelegate {
    private let controller: PowerHoldController

    init(controller: PowerHoldController) {
        self.controller = controller
    }

    func listener(_ listener: NSXPCListener, shouldAcceptNewConnection newConnection: NSXPCConnection) -> Bool {
        let proxy = ClientProxy(controller: controller)
        newConnection.exportedInterface = NSXPCInterface(with: LidAwakeHelperXPCProtocol.self)
        newConnection.exportedObject = proxy

        let cleanup: () -> Void = {
            proxy.handleDisconnect()
        }
        newConnection.invalidationHandler = cleanup
        newConnection.interruptionHandler = cleanup
        newConnection.resume()
        return true
    }
}

// MARK: - CLI Entrypoint

private func printUsage() {
    print("""
    Usage: myvnc-power-helper [options]

    Privileged LaunchDaemon for MyVNC clamshell lid-awake (`simods.myvnc.power`).

    Options:
      --print-plist   Print the SMAppService LaunchDaemon plist XML and exit
      --recover       Run crash-recovery check for stale hold markers and exit
      -h, --help      Show this help message
    """)
}

let args = Array(CommandLine.arguments.dropFirst())
if args.contains("-h") || args.contains("--help") {
    printUsage()
    exit(0)
}
if args.contains("--print-plist") {
    print(HelperConstants.launchDaemonPlistXML)
    exit(0)
}

private let controller = PowerHoldController()
controller.recoverStaleHoldOnStartup()

if args.contains("--recover") {
    exit(0)
}

private let delegate = HelperListenerDelegate(controller: controller)
private let listener = NSXPCListener(machServiceName: HelperConstants.machServiceName)
listener.delegate = delegate

signal(SIGINT, SIG_IGN)
signal(SIGTERM, SIG_IGN)

let signalQueue = DispatchQueue(label: "simods.myvnc.power.signals")
let sigInt = DispatchSource.makeSignalSource(signal: SIGINT, queue: signalQueue)
let sigTerm = DispatchSource.makeSignalSource(signal: SIGTERM, queue: signalQueue)

let shutdown: () -> Void = {
    logStderr("Shutting down; restoring power settings if held.")
    listener.invalidate()
    controller.releaseAllOnShutdown()
    exit(0)
}

sigInt.setEventHandler(handler: shutdown)
sigTerm.setEventHandler(handler: shutdown)
sigInt.resume()
sigTerm.resume()

listener.resume()
dispatchMain()
