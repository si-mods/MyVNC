// SPDX-License-Identifier: GPL-2.0-or-later

import AppKit
import ApplicationServices
import CoreGraphics
import Darwin
import Foundation
import MyVNCHostCore
import Security

private struct CLIOptions {
    var port: UInt16 = WireConstants.defaultPort
    var token: String?
    var identityDir: String?
    var fps: Int = 60
    var codec: VideoCodec = .hevc
    var enableVirtualDisplay = true
    var enableAudio = true
    var enableBonjour = true
    var enableCurtain = false
    var lockOnDisconnect = false
    var enableLidAwake = false
    var enableAdaptiveFPS = true
    var jsonStatus = false
    var stdinEOF = false
    var checkPermissions = false
    var showHelp = false
}

private func printUsage() {
    let text = """
    Usage: myvnc-host [options]

    Options:
      --port <0-65535>        TCP listen port (0 = ephemeral; default: \(WireConstants.defaultPort))
      --token <secret>        Pairing token (or set MYVNC_COMPANION_TOKEN; auto-generates 8-char token if omitted)
      --identity-dir <path>   Persist self-signed TLS key/cert in this directory for a stable TOFU fingerprint
      --fps <30-120>          Max capture frame rate (default: 60)
      --codec <h264|hevc>     Preferred video codec (default: hevc)
      --no-virtual-display    Capture the physical main display instead of creating a virtual one
      --no-audio              Disable ScreenCaptureKit system audio streaming
      --no-bonjour            Disable Bonjour (_myvnc-host._tcp) advertisement
      --curtain               Cover physical displays with a black privacy curtain during sessions
      --lock-on-disconnect    Lock this Mac automatically when a remote session disconnects
      --lid-awake             Keep clamshell MacBook awake during active remote sessions
      --no-adaptive-fps       Disable adaptive idle frame pacing and the refinement of still pictures
      --json-status           Emit newline-delimited JSON status events on stdout
      --stdin-eof             Read JSON control commands on stdin and shut down cleanly on EOF
      --check-permissions     Print JSON Screen Recording & Accessibility permission status and exit
      -h, --help              Show this help message
    """
    print(text)
}

private func parseArgs(_ args: [String]) throws -> CLIOptions {
    var opts = CLIOptions()
    var i = 1
    while i < args.count {
        let arg = args[i]
        switch arg {
        case "-h", "--help":
            opts.showHelp = true
            return opts
        case "--port":
            i += 1
            guard i < args.count, let port = UInt16(args[i]) else {
                throw NSError(domain: "myvnc-host", code: 1, userInfo: [NSLocalizedDescriptionKey: "Invalid value for --port"])
            }
            opts.port = port
        case "--token":
            i += 1
            guard i < args.count, !args[i].isEmpty else {
                throw NSError(domain: "myvnc-host", code: 1, userInfo: [NSLocalizedDescriptionKey: "Missing value for --token"])
            }
            opts.token = args[i]
        case "--identity-dir":
            i += 1
            guard i < args.count, !args[i].isEmpty else {
                throw NSError(domain: "myvnc-host", code: 1, userInfo: [NSLocalizedDescriptionKey: "Missing value for --identity-dir"])
            }
            opts.identityDir = args[i]
        case "--fps":
            i += 1
            guard i < args.count, let fps = Int(args[i]), fps >= 30, fps <= 120 else {
                throw NSError(domain: "myvnc-host", code: 1, userInfo: [NSLocalizedDescriptionKey: "Invalid value for --fps (expected 30-120)"])
            }
            opts.fps = fps
        case "--codec":
            i += 1
            guard i < args.count else {
                throw NSError(domain: "myvnc-host", code: 1, userInfo: [NSLocalizedDescriptionKey: "Missing value for --codec"])
            }
            switch args[i].lowercased() {
            case "h264":
                opts.codec = .h264
            case "hevc", "h265":
                opts.codec = .hevc
            default:
                throw NSError(domain: "myvnc-host", code: 1, userInfo: [NSLocalizedDescriptionKey: "Invalid codec '\(args[i])' (expected h264 or hevc)"])
            }
        case "--no-virtual-display":
            opts.enableVirtualDisplay = false
        case "--no-audio":
            opts.enableAudio = false
        case "--no-bonjour":
            opts.enableBonjour = false
        case "--curtain":
            opts.enableCurtain = true
        case "--lock-on-disconnect":
            opts.lockOnDisconnect = true
        case "--lid-awake":
            opts.enableLidAwake = true
        case "--no-adaptive-fps":
            opts.enableAdaptiveFPS = false
        case "--json-status":
            opts.jsonStatus = true
        case "--stdin-eof":
            opts.stdinEOF = true
        case "--check-permissions":
            opts.checkPermissions = true
        default:
            throw NSError(domain: "myvnc-host", code: 1, userInfo: [NSLocalizedDescriptionKey: "Unknown argument: \(arg)"])
        }
        i += 1
    }
    return opts
}

private func generatePairingToken(length: Int = 8) -> String {
    let alphabet = Array("ABCDEFGHJKLMNPQRSTUVWXYZ23456789")
    var bytes = [UInt8](repeating: 0, count: length)
    let status = SecRandomCopyBytes(kSecRandomDefault, length, &bytes)
    if status != errSecSuccess {
        return String(UUID().uuidString.replacingOccurrences(of: "-", with: "").prefix(length)).uppercased()
    }
    return String(bytes.map { alphabet[Int($0) % alphabet.count] })
}

// The host runs itself with this option; see VirtualDisplayManager.modeHelper.
if CommandLine.arguments.count == 3, CommandLine.arguments[1] == VirtualDisplayManager.setModeOption {
    print(VirtualDisplayManager.setMode(argument: CommandLine.arguments[2]))
    exit(0)
}

if CommandLine.arguments.count == 2, CommandLine.arguments[1] == CurtainGuard.option {
    CurtainGuard.run()
}

private func writeStderr(_ message: String) {
    if let data = (message + "\n").data(using: .utf8) {
        FileHandle.standardError.write(data)
    }
}

private let stdoutQueue = DispatchQueue(label: "com.myvnc.host.stdout")

private func emitJSON(_ object: [String: Any]) {
    stdoutQueue.sync {
        if let data = try? JSONSerialization.data(withJSONObject: object, options: [.sortedKeys]),
           let line = String(data: data, encoding: .utf8) {
            print(line)
            fflush(stdout)
        }
    }
}

private func emitPairingStatus(_ status: PairingManager.PairingStatus) {
    var payload: [String: Any] = [
        "event": "pairing_status",
        "hasPersistentToken": status.hasPersistentToken,
        "activeCodeRemainingSeconds": status.activeCodeRemainingSeconds,
        "enteredDigitsCount": status.enteredDigitsCount,
        "consecutiveFailures": status.consecutiveFailures,
        "isInCooldown": status.isInCooldown,
        "cooldownRemainingSeconds": status.cooldownRemainingSeconds,
        "isLockedOut": status.isLockedOut,
    ]
    if let code = status.activeCode {
        payload["activeCode"] = code
    }
    if let expiresAt = status.activeCodeExpiresAt {
        payload["activeCodeExpiresAt"] = Int64(expiresAt.timeIntervalSince1970)
    }
    emitJSON(payload)
}

private func currentPermissions() -> (screenRecording: Bool, accessibility: Bool) {
    let screen = CGPreflightScreenCaptureAccess()
    let access = AXIsProcessTrusted()
    return (screen, access)
}

// Never show modal macOS Keychain dialogs from this background helper process.
SecKeychainSetUserInteractionAllowed(false)

private let options: CLIOptions
do {
    options = try parseArgs(CommandLine.arguments)
} catch {
    writeStderr("Error: \(error.localizedDescription)")
    printUsage()
    exit(2)
}

if options.showHelp {
    printUsage()
    exit(0)
}

if options.checkPermissions {
    let perms = currentPermissions()
    emitJSON([
        "event": "permissions",
        "screenRecording": perms.screenRecording,
        "accessibility": perms.accessibility,
    ])
    exit(0)
}

let envToken = ProcessInfo.processInfo.environment["MYVNC_COMPANION_TOKEN"]?
    .trimmingCharacters(in: .whitespacesAndNewlines)
let token: String
if let explicit = options.token, !explicit.isEmpty {
    token = explicit
} else if let envToken, !envToken.isEmpty {
    token = envToken
} else {
    token = generatePairingToken()
}

var config = CompanionConfig(
    port: options.port,
    token: token,
    defaultFPS: options.fps,
    codec: options.codec,
    enableVirtualDisplay: options.enableVirtualDisplay,
    enableAudio: options.enableAudio,
    enableBonjour: options.enableBonjour,
    enableCurtain: options.enableCurtain,
    lockOnDisconnect: options.lockOnDisconnect,
    enableLidAwake: options.enableLidAwake,
    enableAdaptiveFPS: options.enableAdaptiveFPS
)
config.displayModeHelper = Bundle.main.executableURL
config.windowStore = FileManager.default.urls(for: .applicationSupportDirectory, in: .userDomainMask).first?
    .appendingPathComponent("MyVNC/moved-windows.json")
let curtainGuard = Bundle.main.executableURL.map { CurtainGuard(executable: $0) }
curtainGuard?.onLog = { writeStderr("[myvnc-host] \($0)") }

let identityDirURL = options.identityDir.map { URL(fileURLWithPath: $0, isDirectory: true) }
let server: CompanionServer
do {
    let identity = try TLSIdentity.loadOrGenerate(in: identityDirURL)
    server = try CompanionServer(config: config, identity: identity, curtainManager: CurtainManager(guardian: curtainGuard))
    server.onLog = { message in
        writeStderr("[myvnc-host] \(message)")
    }
} catch {
    writeStderr("Failed to initialize myvnc-host: \(error)")
    exit(1)
}

let readyQueue = DispatchQueue(label: "com.myvnc.host.ready")
var readyHandled = false
server.onListenerState = { result in
    readyQueue.sync {
        guard !readyHandled else { return }
        readyHandled = true
        switch result {
        case .success(let boundPort):
            if options.jsonStatus {
                let perms = currentPermissions()
                emitJSON([
                    "event": "ready",
                    "port": Int(boundPort),
                    "fingerprint": server.identity.fingerprintSHA256,
                    "virtualDisplay": config.enableVirtualDisplay && server.isVirtualDisplaySupported,
                    "audio": config.enableAudio,
                    "touch": server.isTouchAvailable,
                    "screenRecording": perms.screenRecording,
                    "accessibility": perms.accessibility,
                    "ardConflict": server.isARDConflictActive,
                    "lidAwake": config.enableLidAwake,
                    "curtain": config.enableCurtain,
                    "adaptiveFPS": config.enableAdaptiveFPS,
                ])
            } else {
                let codecName = config.codec == .hevc ? "HEVC" : "H.264"
                let vdStatus = config.enableVirtualDisplay
                    ? (server.isVirtualDisplaySupported ? "enabled" : "unavailable (falling back to main display)")
                    : "disabled"
                let touchStatus = server.isTouchAvailable ? "enabled (CoreHID)" : "unavailable (entitlement missing or macOS < 15)"

                print("""
                MyVNC Mac Companion Host (MYC1 v\(WireConstants.protocolVersion))
                  Listen Port:     \(boundPort) (TLS 1.3)
                  Bonjour Service: \(config.enableBonjour ? WireConstants.serviceType : "disabled")
                  Pairing Token:   \(config.token)
                  Cert SHA-256:    \(server.identity.fingerprintSHA256)
                  Codec / Max FPS: \(codecName) @ \(config.defaultFPS) Hz
                  Virtual Display: \(vdStatus)
                  System Audio:    \(config.enableAudio ? "enabled (48kHz stereo PCM)" : "disabled")
                  Multi-Touch:     \(touchStatus)
                Press Ctrl+C to stop.
                """)
                fflush(stdout)
            }
        case .failure(let error):
            writeStderr("Listener failed: \(error)")
            server.stop()
            exit(1)
        }
    }
}

do {
    try server.start()
} catch {
    writeStderr("Failed to start myvnc-host: \(error)")
    exit(1)
}

signal(SIGINT, SIG_IGN)
signal(SIGTERM, SIG_IGN)

let signalQueue = DispatchQueue(label: "com.myvnc.host.signals")
let sigIntSource = DispatchSource.makeSignalSource(signal: SIGINT, queue: signalQueue)
let sigTermSource = DispatchSource.makeSignalSource(signal: SIGTERM, queue: signalQueue)

let shutdown: () -> Void = {
    writeStderr("[myvnc-host] Shutting down...")
    server.stop()
    exit(0)
}

sigIntSource.setEventHandler(handler: shutdown)
sigTermSource.setEventHandler(handler: shutdown)
sigIntSource.resume()
sigTermSource.resume()

private func handleStdinControlLine(_ lineData: Data) {
    guard !lineData.isEmpty else { return }
    guard let obj = try? JSONSerialization.jsonObject(with: lineData) as? [String: Any],
          let cmd = obj["cmd"] as? String else {
        return
    }
    switch cmd {
    case "generate_code":
        let otc = server.generateOneTimeCode()
        emitJSON([
            "event": "one_time_code",
            "code": otc.code,
            "expiresAt": Int64(otc.expiresAt.timeIntervalSince1970),
            "remainingSeconds": otc.remainingSeconds(at: Date()),
        ])
    case "reset_lockout":
        server.resetPairingLockout()
        emitPairingStatus(server.pairingStatus())
    case "pairing_status":
        emitPairingStatus(server.pairingStatus())
    default:
        break
    }
}

if options.stdinEOF {
    DispatchQueue.global(qos: .utility).async {
        var buf = [UInt8](repeating: 0, count: 1024)
        var pending = Data()
        while true {
            let n = read(STDIN_FILENO, &buf, buf.count)
            if n > 0 {
                pending.append(buf, count: n)
                while let nl = pending.firstIndex(of: 0x0A) {
                    let line = Data(pending[..<nl])
                    pending.removeSubrange(...nl)
                    handleStdinControlLine(line)
                }
                if pending.count > 64 * 1024 {
                    pending.removeAll(keepingCapacity: false)
                }
            } else if n == 0 || (n < 0 && errno != EINTR) {
                if !pending.isEmpty {
                    handleStdinControlLine(pending)
                }
                signalQueue.async(execute: shutdown)
                return
            }
        }
    }
}

// A real run loop, not dispatchMain(): CoreGraphics delivers display changes
// through it. Without them this process keeps a stale display list and cannot
// arrange the virtual display of a later session. And the run loop of an
// application: without its events AppKit misses the display changes too, and the
// privacy curtain stays where a display was. The port keeps the loop running.
RunLoop.main.add(NSMachPort(), forMode: .common)
if CGSessionCopyCurrentDictionary() != nil {
    NSApplication.shared.setActivationPolicy(.prohibited)
    NSApplication.shared.run()
}
while true {
    RunLoop.main.run()
}
