import Darwin
import Foundation
import MyVNCHostCore
import Security

private struct CLIOptions {
    var port: UInt16 = WireConstants.defaultPort
    var token: String?
    var fps: Int = 60
    var codec: VideoCodec = .hevc
    var enableVirtualDisplay = true
    var enableAudio = true
    var enableBonjour = true
    var showHelp = false
}

private func printUsage() {
    let text = """
    Usage: myvnc-host [options]

    Options:
      --port <1-65535>        TCP listen port (default: \(WireConstants.defaultPort))
      --token <secret>        Pairing token (auto-generates 8-char token if omitted)
      --fps <30-120>          Max capture frame rate (default: 60)
      --codec <h264|hevc>     Preferred video codec (default: hevc)
      --no-virtual-display    Capture the physical main display instead of creating a virtual one
      --no-audio              Disable ScreenCaptureKit system audio streaming
      --no-bonjour            Disable Bonjour (_myvnc-host._tcp) advertisement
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
            guard i < args.count, let port = UInt16(args[i]), port > 0 else {
                throw NSError(domain: "myvnc-host", code: 1, userInfo: [NSLocalizedDescriptionKey: "Invalid value for --port"])
            }
            opts.port = port
        case "--token":
            i += 1
            guard i < args.count, !args[i].isEmpty else {
                throw NSError(domain: "myvnc-host", code: 1, userInfo: [NSLocalizedDescriptionKey: "Missing value for --token"])
            }
            opts.token = args[i]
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

private func writeStderr(_ message: String) {
    if let data = (message + "\n").data(using: .utf8) {
        FileHandle.standardError.write(data)
    }
}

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

let token = options.token ?? generatePairingToken()
let config = CompanionConfig(
    port: options.port,
    token: token,
    defaultFPS: options.fps,
    codec: options.codec,
    enableVirtualDisplay: options.enableVirtualDisplay,
    enableAudio: options.enableAudio,
    enableBonjour: options.enableBonjour
)

let server: CompanionServer
do {
    server = try CompanionServer(config: config)
    server.onLog = { message in
        writeStderr("[myvnc-host] \(message)")
    }
    try server.start()
} catch {
    writeStderr("Failed to start myvnc-host: \(error)")
    exit(1)
}

let codecName = config.codec == .hevc ? "HEVC" : "H.264"
let vdStatus = config.enableVirtualDisplay
    ? (server.isVirtualDisplaySupported ? "enabled" : "unavailable (falling back to main display)")
    : "disabled"
let touchStatus = server.isTouchAvailable ? "enabled (CoreHID)" : "unavailable (entitlement missing or macOS < 15)"

print("""
MyVNC Mac Companion Host (MYC1 v\(WireConstants.protocolVersion))
  Listen Port:     \(config.port) (TLS 1.3)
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

dispatchMain()
