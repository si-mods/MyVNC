// SPDX-License-Identifier: GPL-2.0-or-later

import Foundation

/// Locks the Mac when the host ends without taking its curtain down. The
/// curtain's windows go with the process, and would leave the desktop open to
/// the room.
///
/// A second process of this program watches a pipe from the host: `up` and
/// `down` say whether a display is covered, and the end of the pipe means that
/// the host is gone, however it ended. Model: `specs/tla/Curtain.tla`.
public final class CurtainGuard {
    public static let option = "--curtain-guard"
    static let up: UInt8 = 1
    static let down: UInt8 = 0

    private let lock = NSLock()
    private let executable: URL
    private let arguments: [String]
    private var process: Process?
    private var pipe: FileHandle?
    private var covered = false
    public var onLog: ((String) -> Void)?

    public init(executable: URL, arguments: [String] = [CurtainGuard.option]) {
        self.executable = executable
        self.arguments = arguments
    }

    /// Records whether the curtain covers a display. Cheap when nothing changed.
    func set(covered: Bool) {
        lock.lock()
        defer { lock.unlock() }
        let running = process?.isRunning == true
        guard covered != self.covered || (covered && !running) else { return }
        self.covered = covered
        if covered, !running { start() }
        try? pipe?.write(contentsOf: Data([covered ? Self.up : Self.down]))
    }

    private func start() {
        let pipe = Pipe()
        let process = Process()
        process.executableURL = executable
        process.arguments = arguments
        process.environment = [:] // the host's has the pairing code
        process.standardInput = pipe
        process.standardOutput = FileHandle.nullDevice
        process.standardError = FileHandle.nullDevice
        // The guard may be gone; writing to it must not end the host.
        _ = fcntl(pipe.fileHandleForWriting.fileDescriptor, F_SETNOSIGPIPE, 1)
        do {
            try process.run()
        } catch {
            onLog?("Cannot start the curtain's guard: \(error)")
            return
        }
        self.process = process
        self.pipe = pipe.fileHandleForWriting
    }

    /// Runs the guard, in the second process. It outlives what ends the host.
    public static func run() -> Never {
        setsid()
        for number in [SIGHUP, SIGINT, SIGTERM] { signal(number, SIG_IGN) }
        watch(.standardInput, lock: { CurtainManager.lockScreenImmediate() }, isLocked: CompanionServer.defaultIsScreenLocked)
        exit(0)
    }

    /// Returns when the pipe has ended and, if it was needed, the Mac is locked.
    static func watch(
        _ input: FileHandle, lock: () -> Void, isLocked: () -> Bool,
        tries: Int = 50, interval: TimeInterval = 0.2
    ) {
        var covered = false
        while let data = try? input.read(upToCount: 1), let byte = data.first { covered = byte == up }
        guard covered else { return }
        for i in 0..<tries {
            if isLocked() { return }
            if i % 5 == 0 { lock() }
            Thread.sleep(forTimeInterval: interval)
        }
    }
}
