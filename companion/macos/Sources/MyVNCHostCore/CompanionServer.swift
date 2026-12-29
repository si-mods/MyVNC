// SPDX-License-Identifier: GPL-2.0-or-later

import AppKit
import Foundation
import Network
import Security

public struct CompanionConfig: Sendable {
    public var port: UInt16
    public var token: String
    public var defaultFPS: Int
    public var codec: VideoCodec
    public var enableVirtualDisplay: Bool
    public var enableAudio: Bool
    public var enableBonjour: Bool
    public var enableCurtain: Bool
    public var lockOnDisconnect: Bool
    public var enableLidAwake: Bool
    public var enableAdaptiveFPS: Bool
    /// See VirtualDisplayManager.modeHelper.
    public var displayModeHelper: URL?
    /// Where moved windows are kept until they are back, or nil.
    public var windowStore: URL?

    public init(
        port: UInt16 = WireConstants.defaultPort,
        token: String,
        defaultFPS: Int = 60,
        codec: VideoCodec = .hevc,
        enableVirtualDisplay: Bool = true,
        enableAudio: Bool = true,
        enableBonjour: Bool = true,
        enableCurtain: Bool = false,
        lockOnDisconnect: Bool = false,
        enableLidAwake: Bool = false,
        enableAdaptiveFPS: Bool = true
    ) {
        self.port = port
        self.token = token
        self.defaultFPS = min(max(defaultFPS, DisplayBounds.minRefreshHz), DisplayBounds.maxRefreshHz)
        self.codec = codec
        self.enableVirtualDisplay = enableVirtualDisplay
        self.enableAudio = enableAudio
        self.enableBonjour = enableBonjour
        self.enableCurtain = enableCurtain
        self.lockOnDisconnect = lockOnDisconnect
        self.enableLidAwake = enableLidAwake
        self.enableAdaptiveFPS = enableAdaptiveFPS
    }
}

public enum CompanionServerError: Error, CustomStringConvertible {
    case invalidPort(UInt16)
    case randomGenerationFailed(OSStatus)

    public var description: String {
        switch self {
        case .invalidPort(let port):
            return "Invalid TCP port: \(port)"
        case .randomGenerationFailed(let status):
            return "SecRandomCopyBytes failed with OSStatus \(status)"
        }
    }
}

private enum SessionState {
    case awaitingHello
    case awaitingAuth
    case authenticated
    case closing
}

private enum PipelineOp {
    case start(
        displayID: CGDirectDisplayID,
        width: Int,
        height: Int,
        fps: Int,
        isVirtual: Bool,
        previousEncoder: ScreenCaptureEncoder?,
        previousTask: Task<Void, Never>?
    )
    case reconfigure(displayID: CGDirectDisplayID, width: Int, height: Int, fps: Int, isVirtual: Bool)
}

private final class ClientSession {
    let id = UUID()
    let connection: NWConnection
    let frameBuffer = FrameBuffer()
    var state: SessionState = .awaitingHello
    var ownedPipeline = false
    var clientName: String = ""
    var serverNonce = Data()
    var negotiatedCodec: VideoCodec = .hevc
    var negotiatedChroma: VideoChroma = .yuv420
    var requestedGeometry: (logicalW: UInt16, logicalH: UInt16, scaleMilli: UInt16, refreshHz: UInt16) = (1920, 1080, 1000, 60)
    var encoder: ScreenCaptureEncoder?
    var pipelineRunning = false
    var pendingPipelineOp: PipelineOp?
    var pipelineTask: Task<Void, Never>?
    var bitrateController = BitrateController()
    /// What the way carries while it is overloaded, or until it is measured.
    var wayKbps: Int?
    var awaitsRate = false // wayKbps is only a careful start
    var firstPicturePing: UInt64?
    var bitrateKbps: Int { min(bitrateController.currentBitrateKbps, wayKbps ?? .max) }
    let sendGate = SendGate()
    var lastCongestionLog = -TimeInterval.infinity // capture queue only
    var pacer: AdaptiveFramePacer?
    var pacerTimer: DispatchSourceTimer?
    var lastClipboardChangeCount: Int = NSPasteboard.general.changeCount
    var clipboardTimer: DispatchSourceTimer?
    var wantsCursorShape = false
    var cursorScale: Double = 1
    var lastCursorShape: CursorShape?
    var cursorTimer: DispatchSourceTimer?
    var powerActivityTimer: DispatchSourceTimer?
    var streamRecoveryAttempts: Int = 0
    // The UDP path. All but `media`, which stateLock guards, belong to the server queue.
    var wantsUDPMedia = false
    var wantsLinkProbe = false
    var takesParity = false
    var decodesAAC = false
    var media: MediaSession?
    var mediaOnUDP = false
    var lastVideoNumber: UInt32 = 0 // of those sent over UDP
    var lastAudioNumber: UInt32 = 0
    var videoPings: [(number: UInt32, ping: UInt64)] = []

    init(connection: NWConnection) {
        self.connection = connection
    }
}

/// TLS 1.3 MYC1 companion host server managing Bonjour advertisement, mutual
/// HMAC-SHA256 authentication, seamless multi-device session takeover, privacy
/// curtain, lid-awake management, adaptive frame pacing, and clean teardown.
public final class CompanionServer {
    public let config: CompanionConfig
    public let identity: TLSIdentity

    private let queue = DispatchQueue(label: "com.myvnc.host.server")
    private let stateLock = NSLock()
    private let displayManager: VirtualDisplayManager
    private let inputInjector = InputInjector()
    private let windowGatherer: WindowGatherer
    private let touchController = VirtualTouchController()
    private let powerAssertions = PowerAssertionManager()
    private let lidAwakeManager: LidAwakeManager
    private let curtainManager: CurtainManager
    private let screenSharingDetector: ScreenSharingDetector
    private let pairingManager: PairingManager

    private var listener: NWListener?
    private var mediaSocket: MediaSocket?
    /// Tests: whether to lose a datagram.
    var losesDatagram: (() -> Bool)?
    /// Tests: the UDP port to offer, of a slow link in front of this host.
    var offeredMediaPort: UInt16?
    private var activeSession: ClientSession?
    private var pendingSession: ClientSession?
    private var keychainTimer: DispatchSourceTimer?
    private var isStopped = false

    public var onLog: ((String) -> Void)?
    public var onListenerState: ((Result<UInt16, Error>) -> Void)?
    public var screenLockedProvider: () -> Bool = CompanionServer.defaultIsScreenLocked
    /// Whether capture and input keep working on the lock screen, so a client
    /// can unlock this Mac within its MDP session.
    public var supportsDirectUnlock: Bool = CompanionServer.defaultSupportsDirectUnlock
    public var enableCapturePipeline: Bool = true
    /// Returns the system cursor at a scale in pixels per point, or nil when it
    /// is unavailable. Called on the server queue only.
    public var cursorProvider: (Double) -> CursorShape? = CursorCapture().current(scale:)

    /// Observed on macOS 27: ScreenCaptureKit keeps delivering frames and the
    /// lock screen takes CGEvent input. Older versions are unverified and keep
    /// the Screen Sharing bridge. The version comes from the kernel because
    /// availability checks can report a compatibility version for older SDKs.
    public static let defaultSupportsDirectUnlock: Bool = {
        var size = 0
        guard sysctlbyname("kern.osproductversion", nil, &size, nil, 0) == 0, size > 0 else { return false }
        var buf = [CChar](repeating: 0, count: size)
        guard sysctlbyname("kern.osproductversion", &buf, &size, nil, 0) == 0 else { return false }
        return supportsDirectUnlock(osVersion: String(cString: buf))
    }()

    public static func supportsDirectUnlock(osVersion: String) -> Bool {
        guard let major = osVersion.split(separator: ".").first.flatMap({ Int($0) }) else { return false }
        return major >= 27
    }

    /// The screen is locked and this Mac cannot serve its lock screen over MDP.
    private var isLockBlocking: Bool { !supportsDirectUnlock && screenLockedProvider() }

    public static func defaultIsScreenLocked() -> Bool {
        guard let dict = CGSessionCopyCurrentDictionary() as? [String: Any] else {
            return false
        }
        if let locked = dict["CGSSessionScreenIsLocked"] as? Bool {
            return locked
        }
        if let num = dict["CGSSessionScreenIsLocked"] as? NSNumber {
            return num.boolValue
        }
        return false
    }

    public init(
        config: CompanionConfig,
        identity: TLSIdentity? = nil,
        lidAwakeManager: LidAwakeManager = LidAwakeManager(),
        curtainManager: CurtainManager = CurtainManager(),
        screenSharingDetector: ScreenSharingDetector = ScreenSharingDetector(),
        pairingManager: PairingManager? = nil
    ) throws {
        self.config = config
        self.identity = try identity ?? TLSIdentity.generate()
        self.displayManager = VirtualDisplayManager(enabled: config.enableVirtualDisplay)
        self.lidAwakeManager = lidAwakeManager
        self.curtainManager = curtainManager
        self.windowGatherer = WindowGatherer(storeURL: config.windowStore)
        self.screenSharingDetector = screenSharingDetector
        self.pairingManager = pairingManager ?? PairingManager(persistentToken: config.token)
        displayManager.onLog = { [weak self] in self?.log($0) }
        displayManager.modeHelper = config.displayModeHelper
        curtainManager.onOpened = { [weak self] in
            self?.queue.async { self?.giveBackDesktop() }
        }
    }

    /// Somebody at the Mac took over: their windows, the Menu Bar and the Dock
    /// must not stay on a display that they cannot see. The session goes on.
    private func giveBackDesktop() {
        stateLock.lock()
        let active = activeSession != nil
        stateLock.unlock()
        // The curtain is up again when another session began in the meantime.
        guard active, displayManager.isVirtual, !curtainManager.isActive else { return }
        // First, as the places were saved with the virtual display as the main one.
        if windowGatherer.hasSavedFrames { _ = windowGatherer.restore() }
        displayManager.yieldMain()
    }

    deinit {
        stop()
    }

    public var isTouchAvailable: Bool {
        touchController.isAvailable
    }

    public var isVirtualDisplaySupported: Bool {
        VirtualDisplayManager.isSupported
    }

    public var isARDConflictActive: Bool {
        screenSharingDetector.isHighPerformanceHoldingScreens(ownVirtualDisplayIDs: ownVirtualDisplayIDs())
    }

    public var lidAwakeStatus: LidAwakeStatus {
        lidAwakeManager.status()
    }

    @discardableResult
    public func generateOneTimeCode() -> PairingManager.OneTimeCode {
        pairingManager.generateOneTimeCode()
    }

    public func resetPairingLockout() {
        pairingManager.resetLockout()
    }

    public func pairingStatus() -> PairingManager.PairingStatus {
        pairingManager.status()
    }

    public func start() throws {
        queue.async { [weak self] in
            guard let self, let result = self.windowGatherer.restoreLeftovers() else { return }
            self.log("Windows left moved by an earlier run: \(result.restored) back in place, status=\(result.status)")
        }
        let tlsOptions = identity.makeTLSOptions()
        let tcpOptions = NWProtocolTCP.Options()
        tcpOptions.noDelay = true
        let params = NWParameters(tls: tlsOptions, tcp: tcpOptions)

        let nwListener: NWListener
        if config.port == 0 {
            nwListener = try NWListener(using: params)
        } else {
            guard let nwPort = NWEndpoint.Port(rawValue: config.port) else {
                throw CompanionServerError.invalidPort(config.port)
            }
            nwListener = try NWListener(using: params, on: nwPort)
        }
        if config.enableBonjour {
            nwListener.service = NWListener.Service(type: WireConstants.serviceType)
        }

        nwListener.stateUpdateHandler = { [weak self] state in
            guard let self else { return }
            switch state {
            case .ready:
                let boundPort = nwListener.port?.rawValue ?? self.config.port
                self.log("Listening on port \(boundPort) (TLS 1.3)")
                self.openMediaSocket(port: boundPort)
                self.onListenerState?(.success(boundPort))
            case .failed(let error):
                self.log("Listener failed: \(error)")
                self.onListenerState?(.failure(error))
            case .cancelled:
                self.log("Listener cancelled")
            default:
                break
            }
        }

        nwListener.newConnectionHandler = { [weak self] connection in
            self?.handleNewConnection(connection)
        }

        let previousListener: NWListener?
        let previousTimer: DispatchSourceTimer?
        let keepAlive = DispatchSource.makeTimerSource(queue: queue)
        keepAlive.schedule(deadline: .now() + .seconds(30), repeating: .seconds(30))
        keepAlive.setEventHandler { [weak self] in
            self?.identity.ensureUnlocked()
        }

        stateLock.lock()
        previousListener = listener
        previousTimer = keychainTimer
        listener = nwListener
        keychainTimer = keepAlive
        isStopped = false
        stateLock.unlock()

        previousTimer?.cancel()
        previousListener?.cancel()
        keepAlive.resume()
        nwListener.start(queue: queue)
    }

    private func openMediaSocket(port: UInt16) {
        let socket = MediaSocket(port: port)
        if socket == nil { log("UDP port \(port) is not available; pictures and sound stay on TCP") }
        stateLock.lock()
        let old = mediaSocket
        mediaSocket = isStopped ? nil : socket
        stateLock.unlock()
        old?.close()
    }

    public func stop() {
        var sessionToStop: ClientSession?
        var pendingToStop: ClientSession?
        var listenerToCancel: NWListener?
        var timerToCancel: DispatchSourceTimer?
        var hadOwnedPipeline = false

        stateLock.lock()
        guard !isStopped else {
            stateLock.unlock()
            return
        }
        isStopped = true
        listenerToCancel = listener
        listener = nil
        let socketToClose = mediaSocket
        mediaSocket = nil
        timerToCancel = keychainTimer
        keychainTimer = nil
        sessionToStop = activeSession
        activeSession = nil
        pendingToStop = pendingSession
        pendingSession = nil
        if let sessionToStop {
            sessionToStop.state = .closing
            hadOwnedPipeline = sessionToStop.ownedPipeline
        }
        if let pendingToStop {
            pendingToStop.state = .closing
        }
        stateLock.unlock()

        timerToCancel?.cancel()
        listenerToCancel?.cancel()
        socketToClose?.close()

        if let pending = pendingToStop {
            teardownSessionSync(pending, ownedPipeline: false)
        }

        if let session = sessionToStop {
            teardownSessionSync(session, ownedPipeline: hadOwnedPipeline)
        } else {
            curtainManager.deactivate()
            if config.enableLidAwake {
                _ = lidAwakeManager.endHold()
            }
            powerAssertions.endSession()
            if windowGatherer.hasSavedFrames {
                _ = windowGatherer.restore()
            }
            touchController.deactivate()
            displayManager.teardown()
        }

        identity.cleanup()
    }

    // MARK: - Connection Lifecycle

    private func handleNewConnection(_ connection: NWConnection) {
        identity.ensureUnlocked()
        var existingToTeardown: (session: ClientSession, ownedPipeline: Bool)?
        var stalePendingToTeardown: ClientSession?
        let session = ClientSession(connection: connection)
        session.negotiatedCodec = config.codec

        stateLock.lock()
        if isStopped {
            stateLock.unlock()
            connection.cancel()
            return
        }
        if let existing = activeSession {
            if existing.state == .authenticated {
                // Allow the newcomer to authenticate as pendingSession before displacing
                // activeSession so an unauthenticated peer can never disrupt a live session.
                if let oldPending = pendingSession {
                    oldPending.state = .closing
                    stalePendingToTeardown = oldPending
                }
                pendingSession = session
            } else {
                existing.state = .closing
                existingToTeardown = (existing, existing.ownedPipeline)
                if let oldPending = pendingSession {
                    oldPending.state = .closing
                    stalePendingToTeardown = oldPending
                    pendingSession = nil
                }
                activeSession = session
            }
        } else {
            if let oldPending = pendingSession {
                oldPending.state = .closing
                stalePendingToTeardown = oldPending
                pendingSession = nil
            }
            activeSession = session
        }
        stateLock.unlock()

        if let stalePending = stalePendingToTeardown {
            log("Replacing stale pending unauthenticated connection")
            teardownSessionAsync(stalePending, ownedPipeline: false, lockOnDisconnect: false)
        }
        if let existing = existingToTeardown {
            log("Replacing stale unauthenticated connection")
            teardownSessionAsync(existing.session, ownedPipeline: existing.ownedPipeline, lockOnDisconnect: false)
        }

        connection.stateUpdateHandler = { [weak self, weak session] state in
            guard let self, let session else { return }
            switch state {
            case .ready:
                self.log("Client connected from \(connection.endpoint)")
                self.receiveNext(session: session)
            case .failed(let error):
                self.log("Client connection failed: \(error)")
                self.cleanupIfActive(session)
            case .cancelled:
                self.cleanupIfActive(session)
            default:
                break
            }
        }

        connection.start(queue: queue)
    }

    private func cleanupIfActive(_ session: ClientSession) {
        let ownedPipeline: Bool
        let shouldLock: Bool
        let wasPending: Bool

        stateLock.lock()
        session.state = .closing
        if pendingSession?.id == session.id {
            pendingSession = nil
            ownedPipeline = false
            shouldLock = false
            wasPending = true
        } else if activeSession?.id == session.id {
            activeSession = nil
            ownedPipeline = session.ownedPipeline
            shouldLock = ownedPipeline && config.lockOnDisconnect && !isStopped
            wasPending = false
        } else {
            stateLock.unlock()
            return
        }
        stateLock.unlock()

        if wasPending {
            log("Pending unauthenticated client disconnected")
            teardownSessionAsync(session, ownedPipeline: false, lockOnDisconnect: false)
            return
        }
        if ownedPipeline {
            log("Client disconnected; restoring windows and tearing down virtual display")
        } else {
            log("Unauthenticated client disconnected")
        }
        teardownSessionAsync(session, ownedPipeline: ownedPipeline, lockOnDisconnect: shouldLock)
    }

    private func displaceSession(
        _ old: ClientSession,
        takenOverBy clientName: String
    ) -> (encoder: ScreenCaptureEncoder?, pipelineTask: Task<Void, Never>?) {
        stateLock.lock()
        let clipboardTimer = old.clipboardTimer
        old.clipboardTimer = nil
        let powerTimer = old.powerActivityTimer
        old.powerActivityTimer = nil
        let pacerTimer = old.pacerTimer
        old.pacerTimer = nil
        let cursorTimer = old.cursorTimer
        old.cursorTimer = nil
        let encoder = old.encoder
        let pipelineTask = old.pipelineTask
        old.encoder = nil
        old.pendingPipelineOp = nil
        old.pipelineTask = nil
        old.pacer = nil
        stateLock.unlock()

        clipboardTimer?.cancel()
        powerTimer?.cancel()
        pacerTimer?.cancel()
        cursorTimer?.cancel()
        closeMedia(of: old)

        let msg = SessionTakenOver(byClientName: clientName)
        if let encoded = try? msg.encodeFrame() {
            old.connection.send(content: encoded, completion: .contentProcessed { _ in
                old.connection.cancel()
            })
        } else {
            old.connection.cancel()
        }

        return (encoder, pipelineTask)
    }

    private func teardownSessionAsync(_ session: ClientSession, ownedPipeline: Bool, lockOnDisconnect: Bool) {
        stateLock.lock()
        let timer = session.clipboardTimer
        session.clipboardTimer = nil
        let powerTimer = session.powerActivityTimer
        session.powerActivityTimer = nil
        let pacerTimer = session.pacerTimer
        session.pacerTimer = nil
        let cursorTimer = session.cursorTimer
        session.cursorTimer = nil
        let encoder = ownedPipeline ? session.encoder : nil
        let pipelineTask = ownedPipeline ? session.pipelineTask : nil
        if ownedPipeline {
            session.encoder = nil
            session.pendingPipelineOp = nil
            session.pipelineTask = nil
            session.pacer = nil
        }
        stateLock.unlock()

        timer?.cancel()
        powerTimer?.cancel()
        pacerTimer?.cancel()
        cursorTimer?.cancel()
        session.connection.cancel()
        closeMedia(of: session)

        guard ownedPipeline else { return }

        Task { [weak self] in
            if let encoder {
                await encoder.stop()
            }
            if let pipelineTask {
                await pipelineTask.value
            }
            if let encoder {
                await encoder.stop()
            }
            guard let self else { return }
            self.stateLock.lock()
            let canTeardown = self.activeSession.map { !$0.ownedPipeline } ?? true
            self.stateLock.unlock()
            guard canTeardown else { return }
            if self.config.enableLidAwake {
                _ = self.lidAwakeManager.endHold()
            }
            self.powerAssertions.endSession()
            self.inputInjector.resetModifiers()
            if self.windowGatherer.hasSavedFrames {
                _ = self.windowGatherer.restore()
            }
            self.touchController.deactivate()
            self.displayManager.teardown()
            // Last, or the room sees the desktop before it is locked.
            if lockOnDisconnect {
                self.curtainManager.lockThenDeactivate()
            } else {
                self.curtainManager.deactivate()
            }
        }
    }

    private func teardownSessionSync(_ session: ClientSession, ownedPipeline: Bool) {
        stateLock.lock()
        let timer = session.clipboardTimer
        session.clipboardTimer = nil
        let powerTimer = session.powerActivityTimer
        session.powerActivityTimer = nil
        let pacerTimer = session.pacerTimer
        session.pacerTimer = nil
        let cursorTimer = session.cursorTimer
        session.cursorTimer = nil
        let encoder = ownedPipeline ? session.encoder : nil
        let pipelineTask = ownedPipeline ? session.pipelineTask : nil
        if ownedPipeline {
            session.encoder = nil
            session.pendingPipelineOp = nil
            session.pipelineTask = nil
            session.pacer = nil
        }
        stateLock.unlock()

        timer?.cancel()
        powerTimer?.cancel()
        pacerTimer?.cancel()
        cursorTimer?.cancel()
        session.connection.cancel()
        closeMedia(of: session)

        guard ownedPipeline else { return }

        if encoder != nil || pipelineTask != nil {
            let sem = DispatchSemaphore(value: 0)
            Task {
                if let encoder {
                    await encoder.stop()
                }
                if let pipelineTask {
                    await pipelineTask.value
                }
                if let encoder {
                    await encoder.stop()
                }
                sem.signal()
            }
            _ = sem.wait(timeout: .now() + 2.0)
        }

        if config.lockOnDisconnect { curtainManager.lockBeforeExit() }
        curtainManager.deactivate()
        if config.enableLidAwake {
            _ = lidAwakeManager.endHold()
        }
        powerAssertions.endSession()
        inputInjector.resetModifiers()
        if windowGatherer.hasSavedFrames {
            _ = windowGatherer.restore()
        }
        touchController.deactivate()
        displayManager.teardown()
    }

    private func receiveNext(session: ClientSession) {
        session.connection.receive(minimumIncompleteLength: 1, maximumLength: 65_536) { [weak self, weak session] content, _, isComplete, error in
            guard let self, let session else { return }
            guard !self.isSessionClosingOrInactive(session) else { return }

            if let content, !content.isEmpty {
                session.frameBuffer.append(content)
                do {
                    while let frame = try session.frameBuffer.nextFrame() {
                        if self.isSessionClosingOrInactive(session) {
                            return
                        }
                        self.dispatch(frame: frame, session: session)
                        if self.isSessionClosingOrInactive(session) {
                            return
                        }
                    }
                } catch {
                    self.log("Protocol error: \(error)")
                    self.cleanupIfActive(session)
                    return
                }
            }

            if self.isSessionClosingOrInactive(session) {
                return
            }

            if let error {
                self.log("Receive error: \(error)")
                self.cleanupIfActive(session)
                return
            }

            if isComplete {
                self.cleanupIfActive(session)
                return
            }

            guard !self.isSessionClosingOrInactive(session) else { return }
            self.receiveNext(session: session)
        }
    }

    private func send<M: WireMessage>(_ message: M, on session: ClientSession, closeAfterSend: Bool = false) {
        guard let encoded = try? message.encodeFrame() else {
            if closeAfterSend {
                cleanupIfActive(session)
            }
            return
        }
        session.connection.send(content: encoded, completion: .contentProcessed { [weak self, weak session] error in
            guard let self, let session else { return }
            if let error {
                if closeAfterSend || !self.isSessionClosingOrInactive(session) {
                    if !self.isSessionClosingOrInactive(session) {
                        self.log("Send error: \(error)")
                    }
                    self.cleanupIfActive(session)
                }
                return
            }
            if closeAfterSend {
                self.cleanupIfActive(session)
            }
        })
    }

    // MARK: - Message Dispatch

    private func dispatch(frame: Frame, session: ClientSession) {
        let state = sessionState(for: session)
        guard state != .closing else { return }

        guard let msgType = MessageType(rawValue: frame.type) else {
            log("Ignoring unknown message type 0x\(String(format: "%02x", frame.type))")
            return
        }

        do {
            switch msgType {
            case .hello:
                guard state == .awaitingHello else { return }
                let hello = try Hello.decodePayload(frame.payload)
                handleHello(hello, session: session)

            case .auth:
                guard state == .awaitingAuth else { return }
                let auth = try Auth.decodePayload(frame.payload)
                handleAuth(auth, session: session)

            case .ping:
                let ping = try Ping.decodePayload(frame.payload)
                send(Pong(timestampNs: ping.timestampNs), on: session)

            case .pong:
                let ping = try Pong.decodePayload(frame.payload).timestampNs
                session.sendGate.answered(ping)
                if let first = session.firstPicturePing, ping >= first { scheduleEndOfCarefulStart(of: session) }

            case .configureDisplay:
                guard state == .authenticated else { return }
                let cfg = try ConfigureDisplay.decodePayload(frame.payload)
                handleConfigureDisplay(cfg, session: session)

            case .gatherWindows:
                guard state == .authenticated else { return }
                let req = try GatherWindows.decodePayload(frame.payload)
                handleGatherWindows(req, session: session)

            case .pointerEvent:
                guard state == .authenticated else { return }
                let ev = try PointerEvent.decodePayload(frame.payload)
                powerAssertions.declareUserActivity(throttled: true)
                recordPacerUserInput(for: session)
                inputInjector.handlePointer(ev, displayID: displayManager.activeDisplayID)

            case .scrollEvent:
                guard state == .authenticated else { return }
                let ev = try ScrollEvent.decodePayload(frame.payload)
                powerAssertions.declareUserActivity(throttled: true)
                recordPacerUserInput(for: session)
                inputInjector.handleScroll(ev)

            case .keyEvent:
                guard state == .authenticated else { return }
                let ev = try KeyEvent.decodePayload(frame.payload)
                powerAssertions.declareUserActivity(throttled: true)
                recordPacerUserInput(for: session)
                curtainManager.noteRemoteKey()
                inputInjector.handleKey(ev)

            case .touchEvent:
                guard state == .authenticated else { return }
                let ev = try TouchEvent.decodePayload(frame.payload)
                powerAssertions.declareUserActivity(throttled: true)
                recordPacerUserInput(for: session)
                touchController.send(ev)

            case .clipboard:
                guard state == .authenticated else { return }
                let clip = try Clipboard.decodePayload(frame.payload)
                handleIncomingClipboard(clip, session: session)

            case .requestKeyframe:
                guard state == .authenticated else { return }
                _ = try RequestKeyframe.decodePayload(frame.payload)
                getEncoder(for: session)?.forceKeyframe()

            case .feedback:
                guard state == .authenticated else { return }
                let fb = try Feedback.decodePayload(frame.payload)
                let oldBitrate = session.bitrateKbps
                session.media?.setBitrate(kbps: session.bitrateController.apply(feedback: fb))
                endCarefulStart(of: session)
                applyBitrate(for: session, from: oldBitrate)

            case .welcome, .authResult, .videoFrame, .audioFrame, .sessionTakenOver, .displayChanged, .gatherResult, .cursorShape,
                 .mediaOffer, .mediaSwitch:
                // Server-to-client messages ignored if unexpectedly received.
                break
            }
        } catch {
            log("Failed decoding \(msgType): \(error)")
            cleanupIfActive(session)
        }
    }

    private func handleHello(_ hello: Hello, session: ClientSession) {
        guard hello.version == WireConstants.protocolVersion else {
            log("Unsupported client protocol version \(hello.version)")
            setSessionClosing(session)
            cleanupIfActive(session)
            return
        }

        session.clientName = hello.clientName
        session.wantsCursorShape = hello.caps.contains(.cursorShape)
        session.wantsUDPMedia = hello.caps.contains(.udpMedia)
        session.wantsLinkProbe = hello.caps.contains(.linkProbe)
        session.takesParity = hello.caps.contains(.parity)
        session.decodesAAC = hello.caps.contains(.audioAAC)

        if config.codec == .hevc && hello.caps.contains(.hevc) {
            session.negotiatedCodec = .hevc
        } else {
            session.negotiatedCodec = .h264
        }
        session.negotiatedChroma = session.negotiatedCodec == .hevc && hello.caps.contains(.hevc444) ? .yuv444 : .yuv420

        let targetFPS = hello.maxFPS > 0
            ? UInt16(min(Int(hello.maxFPS), config.defaultFPS))
            : UInt16(config.defaultFPS)

        session.requestedGeometry = (
            logicalW: hello.logicalW > 0 ? hello.logicalW : UInt16(DisplayBounds.defaultLogicalWidth),
            logicalH: hello.logicalH > 0 ? hello.logicalH : UInt16(DisplayBounds.defaultLogicalHeight),
            scaleMilli: hello.scaleMilli > 0 ? hello.scaleMilli : UInt16(DisplayBounds.minScaleMilli),
            refreshHz: targetFPS
        )

        guard let nonce = try? randomBytes(count: WireConstants.nonceSize) else {
            log("Failed generating server nonce")
            setSessionClosing(session)
            cleanupIfActive(session)
            return
        }
        session.serverNonce = nonce
        stateLock.lock()
        guard (activeSession?.id == session.id || pendingSession?.id == session.id),
              session.state == .awaitingHello else {
            stateLock.unlock()
            return
        }
        session.state = .awaitingAuth
        stateLock.unlock()

        let preview = clampDisplayGeometry(
            logicalW: Int(session.requestedGeometry.logicalW),
            logicalH: Int(session.requestedGeometry.logicalH),
            scaleMilli: Int(session.requestedGeometry.scaleMilli),
            refreshHz: Int(session.requestedGeometry.refreshHz)
        )

        let hostName = Host.current().localizedName ?? ProcessInfo.processInfo.hostName
        let osVersion = ProcessInfo.processInfo.operatingSystemVersionString

        let welcome = Welcome(
            version: WireConstants.protocolVersion,
            caps: serverCaps(),
            pixelW: UInt16(clamping: preview.pixelWidth),
            pixelH: UInt16(clamping: preview.pixelHeight),
            scaleMilli: UInt16(clamping: preview.scaleMilli),
            refreshHz: UInt16(clamping: preview.refreshHz),
            serverNonce: nonce,
            hostName: hostName,
            osVersion: osVersion
        )
        send(welcome, on: session)
    }

    private func handleAuth(_ auth: Auth, session: ClientSession) {
        let (verification, matchedSecret) = pairingManager.verifyWithMatchedSecret { candidate in
            guard let expected = try? computeClientProof(
                token: candidate,
                serverNonce: session.serverNonce,
                clientNonce: auth.clientNonce
            ) else {
                return false
            }
            return constantTimeEqual(expected, auth.clientProof)
        }

        guard case .accepted = verification, let secret = matchedSecret else {
            let reason = verification.authFailureReason ?? "invalid token"
            log("Authentication failed: \(reason)")
            setSessionClosing(session)
            let failure = AuthResult(
                ok: false,
                serverProof: Data(count: WireConstants.proofSize),
                reason: reason
            )
            send(failure, on: session, closeAfterSend: true)
            return
        }

        guard let serverProof = try? computeServerProof(
            token: secret,
            serverNonce: session.serverNonce,
            clientNonce: auth.clientNonce
        ) else {
            setSessionClosing(session)
            cleanupIfActive(session)
            return
        }

        if isLockBlocking {
            log("Rejecting companion session: macOS screen is locked and direct unlock is unsupported")
            setSessionClosing(session)
            let locked = AuthResult(
                ok: false,
                serverProof: Data(count: WireConstants.proofSize),
                reason: "screen_locked: macOS screen is locked"
            )
            send(locked, on: session, closeAfterSend: true)
            return
        }

        var displaced: ClientSession?
        stateLock.lock()
        let isPending = pendingSession?.id == session.id
        let isActive = activeSession?.id == session.id
        guard (isPending || isActive), session.state == .awaitingAuth else {
            stateLock.unlock()
            return
        }
        if isPending {
            pendingSession = nil
            if let old = activeSession {
                old.state = .closing
                old.ownedPipeline = false
                displaced = old
            }
            activeSession = session
        }
        session.state = .authenticated
        session.ownedPipeline = true
        stateLock.unlock()

        var displacedResources: (encoder: ScreenCaptureEncoder?, pipelineTask: Task<Void, Never>?)?
        if let displaced {
            let takerName = session.clientName.isEmpty ? "another device" : session.clientName
            log("Session taken over by \(takerName); notifying displaced client")
            displacedResources = displaceSession(displaced, takenOverBy: session.clientName)
        }

        send(AuthResult(ok: true, serverProof: serverProof, reason: ""), on: session)
        log("Client authenticated (codec: \(session.negotiatedCodec == .hevc ? "HEVC" : "H.264"))")

        inputInjector.resetModifiers() // left down by an earlier session, Screen Sharing's included
        powerAssertions.beginSession()
        if config.enableLidAwake {
            _ = lidAwakeManager.beginHold()
        }
        startPowerActivityMonitor(for: session)
        startAuthenticatedPipeline(
            for: session,
            previousEncoder: displacedResources?.encoder,
            previousPipelineTask: displacedResources?.pipelineTask
        )
    }

    private func startAuthenticatedPipeline(
        for session: ClientSession,
        previousEncoder: ScreenCaptureEncoder? = nil,
        previousPipelineTask: Task<Void, Never>? = nil
    ) {
        guard isSessionAuthenticated(session) else { return }

        // Making the display takes a moment, in which the client measures the link.
        startMedia(for: session)

        let req = session.requestedGeometry
        displayManager.claimMain()
        let displayResult = displayManager.configure(
            logicalW: req.logicalW,
            logicalH: req.logicalH,
            scaleMilli: req.scaleMilli,
            refreshHz: req.refreshHz
        )

        send(
            DisplayChanged(
                pixelW: UInt16(clamping: displayResult.geometry.pixelWidth),
                pixelH: UInt16(clamping: displayResult.geometry.pixelHeight),
                scaleMilli: UInt16(clamping: displayResult.geometry.scaleMilli),
                refreshHz: UInt16(clamping: displayResult.geometry.refreshHz),
                virtual: displayResult.isVirtual
            ),
            on: session
        )

        // The cursor leaves the video only once the client has its shape, so a
        // host that cannot read the cursor still shows one.
        session.cursorScale = Double(displayResult.geometry.scaleMilli) / 1000
        let sendsCursor = session.wantsCursorShape && sendCursorShapeIfChanged(to: session)

        var curtainWindowIDs: Set<CGWindowID> = []
        if config.enableCurtain {
            let excluded: Set<CGDirectDisplayID> = displayResult.isVirtual ? [displayResult.displayID] : []
            curtainWindowIDs = curtainManager.activate(excludingDisplayIDs: excluded)
        }

        let encoder = ScreenCaptureEncoder(
            codec: session.negotiatedCodec,
            chroma: session.negotiatedChroma,
            width: displayResult.geometry.pixelWidth,
            height: displayResult.geometry.pixelHeight,
            fps: displayResult.geometry.refreshHz,
            bitrateKbps: session.bitrateKbps,
            captureAudio: config.enableAudio,
            showsCursor: !sendsCursor
        )
        if !curtainWindowIDs.isEmpty {
            encoder.updateExcludedWindowIDs(curtainWindowIDs)
        }

        encoder.onLog = { [weak self] in self?.log($0) }
        encoder.sendsAAC = session.decodesAAC

        // Measures the round trip before pictures fill the connection.
        send(Ping(timestampNs: session.sendGate.probeSent()), on: session)

        encoder.admitsPicture = { [weak self, weak session] in
            guard let self, let session else { return true }
            let open = session.sendGate.admitPicture()
            if !open, SendGate.now() - session.lastCongestionLog >= 10 {
                session.lastCongestionLog = SendGate.now()
                self.log("Link congested: holding pictures until the client catches up")
            }
            return open
        }
        encoder.recentWay = { [weak session] in session?.sendGate.recentWay() }
        encoder.wasHeldLong = { [weak session] in session?.sendGate.takeClosedLong() ?? false }
        encoder.onPictureDropped = { [weak session] in session?.sendGate.pictureDropped() }
        encoder.onVideoFrame = { [weak self, weak session] videoFrame in
            guard let self, let session else { return }
            self.queue.async {
                guard self.isSessionAuthenticated(session) else { return }
                if self.sendOverUDP(videoFrame, session: session) { return }
                self.send(videoFrame, on: session)
                let ping = session.sendGate.pictureSent(bytes: videoFrame.bitstream.count)
                if session.firstPicturePing == nil { session.firstPicturePing = ping }
                self.send(Ping(timestampNs: ping), on: session)
            }
        }
        encoder.onAudioFrame = { [weak self, weak session] audioFrame in
            guard let self, let session else { return }
            self.queue.async {
                guard self.isSessionAuthenticated(session), session.sendGate.allowsAudio() else { return }
                if session.mediaOnUDP, let media = session.media, let payload = try? audioFrame.encodePayload() {
                    session.lastAudioNumber += 1
                    media.sendAudio(payload, number: session.lastAudioNumber)
                    return
                }
                self.send(audioFrame, on: session)
                if let ping = session.sendGate.audioSent() {
                    self.send(Ping(timestampNs: ping), on: session)
                }
            }
        }
        encoder.onFrameActivity = { [weak self, weak session] changed in
            guard let self, let session else { return }
            self.queue.async {
                self.handleFrameActivity(changed: changed, session: session)
            }
        }
        encoder.onStreamError = { [weak self, weak session] error in
            guard let self else { return }
            self.log("Capture stream stopped with error: \(error)")
            guard let session else { return }
            self.queue.async {
                self.handleCaptureStreamError(error, session: session)
            }
        }

        stateLock.lock()
        guard activeSession?.id == session.id, session.state == .authenticated else {
            stateLock.unlock()
            return
        }
        session.encoder = encoder
        if config.enableAdaptiveFPS {
            session.pacer = AdaptiveFramePacer(maxFPS: displayResult.geometry.refreshHz)
        } else {
            session.pacer = nil
        }
        stateLock.unlock()

        startClipboardMonitor(for: session)
        if sendsCursor {
            startCursorMonitor(for: session)
        }
        if config.enableAdaptiveFPS {
            startPacerTimer(for: session)
        }

        guard enableCapturePipeline else {
            if previousEncoder != nil || previousPipelineTask != nil {
                Task {
                    if let previousEncoder {
                        await previousEncoder.stop()
                    }
                    if let previousPipelineTask {
                        await previousPipelineTask.value
                    }
                }
            }
            return
        }

        enqueuePipelineOp(
            .start(
                displayID: displayResult.displayID,
                width: displayResult.geometry.pixelWidth,
                height: displayResult.geometry.pixelHeight,
                fps: displayResult.geometry.refreshHz,
                isVirtual: displayResult.isVirtual,
                previousEncoder: previousEncoder,
                previousTask: previousPipelineTask
            ),
            for: session,
            encoder: encoder
        )
    }

    // MARK: - UDP path

    private func startMedia(for session: ClientSession) {
        guard session.wantsUDPMedia else { return }
        stateLock.lock()
        let socket = mediaSocket
        stateLock.unlock()
        guard let media = socket?.makeSession() else { return }
        media.loses = losesDatagram
        media.measuresLink = session.wantsLinkProbe
        media.takesParity = session.takesParity
        if session.wantsLinkProbe {
            // Without UDP the client times the first picture instead, which must be
            // small for that: the way may carry very little.
            (session.awaitsRate, session.wayKbps) = (true, Self.carefulKbps)
            session.sendGate.awaitBitrate(until: SendGate.now() + 0.6)
        }
        media.setBitrate(kbps: session.bitrateController.currentBitrateKbps)
        media.onPath = { [weak self, weak session] udp in
            self?.queue.async {
                guard let self, let session, self.isSessionAuthenticated(session) else { return }
                self.changePath(udp: udp, session: session)
            }
        }
        media.onLimit = { [weak self, weak session] kbps in
            self?.queue.async {
                guard let self, let session, self.isSessionAuthenticated(session) else { return }
                let oldBitrate = session.bitrateKbps
                session.awaitsRate = false
                session.wayKbps = kbps.map { $0 * 4 / 5 }
                self.applyBitrate(for: session, from: oldBitrate)
                self.getEncoder(for: session)?.setCongested(kbps != nil)
            }
        }
        media.onArrived = { [weak session] in session?.sendGate.arrived(bytes: $0) }
        media.onShed = { [weak self, weak session] in
            self?.queue.async {
                guard let self, let session, self.isSessionAuthenticated(session) else { return }
                session.videoPings = []
                session.sendGate.forgetPictures()
                self.log("Link became slower: starting over at \(session.bitrateKbps) kbit/s")
                self.getEncoder(for: session)?.startOver()
            }
        }
        media.onVideoDone = { [weak self, weak session] number in
            self?.queue.async {
                guard let self, let session else { return }
                self.scheduleEndOfCarefulStart(of: session)
                guard let last = session.videoPings.lastIndex(where: { $0.number <= number }) else { return }
                session.sendGate.answered(session.videoPings[last].ping)
                session.videoPings.removeFirst(last + 1)
            }
        }
        stateLock.lock()
        let closing = session.state == .closing
        if !closing { session.media = media }
        stateLock.unlock()
        guard !closing else { return media.close() }
        var offer = media.offer
        if let offeredMediaPort { offer.port = offeredMediaPort }
        send(offer, on: session)
    }

    /// The bitrate of the first picture while nothing is known of the way.
    private static let carefulKbps = 1500

    /// The first picture has arrived. A client that can time it says so in a
    /// moment; without that the usual bitrate follows.
    private func scheduleEndOfCarefulStart(of session: ClientSession) {
        guard session.awaitsRate else { return }
        queue.asyncAfter(deadline: .now() + 0.2) { [weak self, weak session] in
            guard let self, let session else { return }
            self.endCarefulStart(of: session)
        }
    }

    private func endCarefulStart(of session: ClientSession) {
        guard session.awaitsRate else { return }
        let oldBitrate = session.bitrateKbps
        (session.awaitsRate, session.wayKbps) = (false, nil)
        applyBitrate(for: session, from: oldBitrate)
    }

    private func applyBitrate(for session: ClientSession, from old: Int) {
        let kbps = session.bitrateKbps
        session.sendGate.setBitrate(kbps: kbps)
        if kbps != old { getEncoder(for: session)?.updateBitrate(kbps: kbps) }
    }

    private func closeMedia(of session: ClientSession) {
        stateLock.lock()
        let media = session.media
        session.media = nil
        stateLock.unlock()
        media?.close()
    }

    /// The message goes into the TCP stream after the last picture sent there.
    private func changePath(udp: Bool, session: ClientSession) {
        guard session.mediaOnUDP != udp else { return }
        session.mediaOnUDP = udp
        session.videoPings = []
        log("Pictures and sound over \(udp ? "UDP" : "TCP")")
        if !session.awaitsRate, session.wayKbps != nil {
            let oldBitrate = session.bitrateKbps
            session.wayKbps = nil // a limit of the way before
            applyBitrate(for: session, from: oldBitrate)
            getEncoder(for: session)?.setCongested(false)
        }
        send(MediaSwitch(udp: udp, nextVideo: session.lastVideoNumber + 1, nextAudio: session.lastAudioNumber + 1), on: session)
        if !udp {
            // Pictures lost on the way leave a gap. The ping's answer clears the
            // send gate of those that never will be answered.
            send(Ping(timestampNs: session.sendGate.probeSent()), on: session)
            getEncoder(for: session)?.forceKeyframe()
        }
    }

    private func sendOverUDP(_ frame: VideoFrame, session: ClientSession) -> Bool {
        guard session.mediaOnUDP, let media = session.media, let payload = try? frame.encodePayload() else { return false }
        session.lastVideoNumber += 1
        session.videoPings.append((session.lastVideoNumber, session.sendGate.pictureSent(bytes: payload.count)))
        media.sendVideo(payload, number: session.lastVideoNumber, key: frame.isKeyframe)
        return true
    }

    private func handleConfigureDisplay(_ req: ConfigureDisplay, session: ClientSession) {
        guard isSessionAuthenticated(session) else { return }

        // Growing the display recreates it, which can stop the capture; the
        // recovery must then bring back this size, not the one of the Hello.
        stateLock.lock()
        session.requestedGeometry = (req.logicalW, req.logicalH, req.scaleMilli, req.refreshHz)
        stateLock.unlock()

        let result = displayManager.configure(
            logicalW: req.logicalW,
            logicalH: req.logicalH,
            scaleMilli: req.scaleMilli,
            refreshHz: req.refreshHz
        )
        send(
            DisplayChanged(
                pixelW: UInt16(clamping: result.geometry.pixelWidth),
                pixelH: UInt16(clamping: result.geometry.pixelHeight),
                scaleMilli: UInt16(clamping: result.geometry.scaleMilli),
                refreshHz: UInt16(clamping: result.geometry.refreshHz),
                virtual: result.isVirtual
            ),
            on: session
        )

        session.cursorScale = Double(result.geometry.scaleMilli) / 1000

        guard let encoder = getEncoder(for: session) else { return }
        if config.enableCurtain {
            let excluded: Set<CGDirectDisplayID> = result.isVirtual ? [result.displayID] : []
            let curtainIDs = curtainManager.refresh(excludingDisplayIDs: excluded)
            encoder.updateExcludedWindowIDs(curtainIDs)
        }
        if config.enableAdaptiveFPS {
            var pacerAction: AdaptiveFramePacer.PacerAction?
            stateLock.lock()
            if activeSession?.id == session.id, session.state == .authenticated {
                pacerAction = session.pacer?.updateMaxFPS(result.geometry.refreshHz)
            }
            stateLock.unlock()
            if let pacerAction {
                applyPacerAction(pacerAction, for: session)
            }
        }
        guard enableCapturePipeline else { return }
        enqueuePipelineOp(
            .reconfigure(
                displayID: result.displayID,
                width: result.geometry.pixelWidth,
                height: result.geometry.pixelHeight,
                fps: result.geometry.refreshHz,
                isVirtual: result.isVirtual
            ),
            for: session,
            encoder: encoder
        )
    }

    private func enqueuePipelineOp(_ op: PipelineOp, for session: ClientSession, encoder: ScreenCaptureEncoder) {
        stateLock.lock()
        guard activeSession?.id == session.id, session.state == .authenticated else {
            stateLock.unlock()
            return
        }
        if case .start(_, _, _, _, _, let prevEncoder, let prevTask) = session.pendingPipelineOp,
           case .reconfigure(let displayID, let width, let height, let fps, let isVirtual) = op {
            session.pendingPipelineOp = .start(
                displayID: displayID,
                width: width,
                height: height,
                fps: fps,
                isVirtual: isVirtual,
                previousEncoder: prevEncoder,
                previousTask: prevTask
            )
        } else {
            session.pendingPipelineOp = op
        }
        if !session.pipelineRunning {
            session.pipelineRunning = true
            session.pipelineTask = Task { [weak self, weak session] in
                guard let self, let session else { return }
                await self.runPipelineLoop(for: session, encoder: encoder)
            }
        }
        stateLock.unlock()
    }

    private func runPipelineLoop(for session: ClientSession, encoder: ScreenCaptureEncoder) async {
        while true {
            stateLock.lock()
            guard activeSession?.id == session.id,
                  session.state == .authenticated,
                  let nextOp = session.pendingPipelineOp else {
                session.pipelineRunning = false
                session.pendingPipelineOp = nil
                session.pipelineTask = nil
                stateLock.unlock()
                return
            }
            session.pendingPipelineOp = nil
            stateLock.unlock()

            switch nextOp {
            case .start(let displayID, let width, let height, let fps, let isVirtual, let previousEncoder, let previousTask):
                if let previousEncoder {
                    await previousEncoder.stop()
                }
                if let previousTask {
                    await previousTask.value
                }
                if touchController.isAvailable {
                    _ = await touchController.activate()
                }
                guard isSessionAuthenticated(session) else { continue }
                do {
                    try await encoder.start(displayID: displayID)
                    guard isSessionAuthenticated(session) else { continue }
                    stateLock.lock()
                    session.streamRecoveryAttempts = 0
                    stateLock.unlock()
                    log("Capture started: \(width)x\(height)@\(fps)Hz (virtual=\(isVirtual))")
                    if isVirtual, !windowGatherer.hasSavedFrames, !displayManager.hasYieldedMain {
                        queue.asyncAfter(deadline: .now() + .milliseconds(300)) { [weak self, weak session] in
                            guard let self, let session, self.isSessionAuthenticated(session) else { return }
                            let gathered = self.windowGatherer.gather(
                                targetDisplayID: displayID,
                                isVirtualDisplay: true
                            )
                            self.log("Auto-gathered windows onto virtual display: moved=\(gathered.moved) status=\(gathered.status)")
                            self.send(gathered, on: session)
                        }
                    }
                } catch {
                    log("Failed starting capture encoder: \(error)")
                    queue.async { [weak self, weak session] in
                        guard let self, let session else { return }
                        self.cleanupIfActive(session)
                    }
                    stateLock.lock()
                    if activeSession?.id == session.id {
                        session.state = .closing
                    }
                    session.pipelineRunning = false
                    session.pendingPipelineOp = nil
                    session.pipelineTask = nil
                    stateLock.unlock()
                    return
                }

            case .reconfigure(let displayID, let width, let height, let fps, _):
                do {
                    try await encoder.reconfigure(
                        displayID: displayID,
                        width: width,
                        height: height,
                        fps: fps
                    )
                } catch {
                    if isSessionAuthenticated(session) {
                        log("Failed reconfiguring capture encoder: \(error)")
                    }
                }
            }
        }
    }

    private func handleGatherWindows(_ req: GatherWindows, session: ClientSession) {
        let result: GatherResult
        if req.restore {
            result = windowGatherer.restore()
        } else {
            displayManager.claimMain() // the viewer wants the desktop back
            result = windowGatherer.gather(
                targetDisplayID: displayManager.activeDisplayID,
                isVirtualDisplay: displayManager.isVirtual
            )
        }
        send(result, on: session)
    }

    private func handleIncomingClipboard(_ clip: Clipboard, session: ClientSession) {
        let pb = NSPasteboard.general
        pb.clearContents()
        pb.setString(clip.text, forType: .string)
        session.lastClipboardChangeCount = pb.changeCount
    }

    private func handleCaptureStreamError(_ error: Error, session: ClientSession) {
        guard isSessionAuthenticated(session) else { return }
        if isLockBlocking {
            log("Capture interrupted while macOS screen is locked; closing session")
            cleanupIfActive(session)
            return
        }

        stateLock.lock()
        session.streamRecoveryAttempts += 1
        let attempt = session.streamRecoveryAttempts
        let req = session.requestedGeometry
        stateLock.unlock()

        let maxAttempts = 3
        guard attempt <= maxAttempts else {
            log("Capture stream recovery exhausted after \(maxAttempts) attempts; closing session")
            cleanupIfActive(session)
            return
        }

        let delayMs = attempt * 350
        log("Transient capture stop (attempt \(attempt)/\(maxAttempts)); recovering display in \(delayMs)ms")
        powerAssertions.declareUserActivity(throttled: false)

        queue.asyncAfter(deadline: .now() + .milliseconds(delayMs)) { [weak self, weak session] in
            guard let self, let session, self.isSessionAuthenticated(session) else { return }
            if self.isLockBlocking {
                self.log("macOS screen locked during capture recovery; closing session")
                self.cleanupIfActive(session)
                return
            }
            let result = self.displayManager.configure(
                logicalW: req.logicalW,
                logicalH: req.logicalH,
                scaleMilli: req.scaleMilli,
                refreshHz: req.refreshHz
            )
            self.send(
                DisplayChanged(
                    pixelW: UInt16(clamping: result.geometry.pixelWidth),
                    pixelH: UInt16(clamping: result.geometry.pixelHeight),
                    scaleMilli: UInt16(clamping: result.geometry.scaleMilli),
                    refreshHz: UInt16(clamping: result.geometry.refreshHz),
                    virtual: result.isVirtual
                ),
                on: session
            )
            session.cursorScale = Double(result.geometry.scaleMilli) / 1000
            guard let encoder = self.getEncoder(for: session) else { return }
            self.enqueuePipelineOp(
                .start(
                    displayID: result.displayID,
                    width: result.geometry.pixelWidth,
                    height: result.geometry.pixelHeight,
                    fps: result.geometry.refreshHz,
                    isVirtual: result.isVirtual,
                    previousEncoder: nil,
                    previousTask: nil
                ),
                for: session,
                encoder: encoder
            )
        }
    }

    private func startPowerActivityMonitor(for session: ClientSession) {
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .seconds(30), repeating: .seconds(30))
        timer.setEventHandler { [weak self, weak session] in
            guard let self, let session, self.isSessionAuthenticated(session) else { return }
            self.powerAssertions.declareUserActivity(throttled: false)
        }

        stateLock.lock()
        guard activeSession?.id == session.id, session.state == .authenticated else {
            stateLock.unlock()
            timer.cancel()
            return
        }
        let previousTimer = session.powerActivityTimer
        session.powerActivityTimer = timer
        stateLock.unlock()

        previousTimer?.cancel()
        timer.resume()
    }

    private func startClipboardMonitor(for session: ClientSession) {
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .milliseconds(500), repeating: .milliseconds(500))
        timer.setEventHandler { [weak self, weak session] in
            guard let self, let session, self.isSessionAuthenticated(session) else { return }
            let pb = NSPasteboard.general
            let currentCount = pb.changeCount
            guard currentCount != session.lastClipboardChangeCount else { return }
            session.lastClipboardChangeCount = currentCount
            guard let text = pb.string(forType: .string), !text.isEmpty else { return }
            guard text.utf8.count <= WireConstants.maxClipboardSize else {
                self.log("Skipping oversized clipboard text (\(text.utf8.count) bytes > \(WireConstants.maxClipboardSize))")
                return
            }
            self.send(Clipboard(text: text), on: session)
        }

        stateLock.lock()
        guard activeSession?.id == session.id, session.state == .authenticated else {
            stateLock.unlock()
            timer.cancel()
            return
        }
        let previousTimer = session.clipboardTimer
        session.clipboardTimer = timer
        stateLock.unlock()

        previousTimer?.cancel()
        timer.resume()
    }

    /// Sends the system cursor if it differs from what the client has. Returns
    /// false when the client has no shape because macOS does not provide one.
    @discardableResult
    private func sendCursorShapeIfChanged(to session: ClientSession) -> Bool {
        guard let shape = cursorProvider(session.cursorScale) else {
            return session.lastCursorShape != nil
        }
        if shape != session.lastCursorShape {
            session.lastCursorShape = shape
            send(shape, on: session)
        }
        return true
    }

    private func startCursorMonitor(for session: ClientSession) {
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .milliseconds(16), repeating: .milliseconds(16), leeway: .milliseconds(4))
        timer.setEventHandler { [weak self, weak session] in
            guard let self, let session, self.isSessionAuthenticated(session) else { return }
            self.sendCursorShapeIfChanged(to: session)
        }

        stateLock.lock()
        guard activeSession?.id == session.id, session.state == .authenticated else {
            stateLock.unlock()
            timer.cancel()
            return
        }
        let previousTimer = session.cursorTimer
        session.cursorTimer = timer
        stateLock.unlock()

        previousTimer?.cancel()
        timer.resume()
    }

    private func startPacerTimer(for session: ClientSession) {
        let timer = DispatchSource.makeTimerSource(queue: queue)
        timer.schedule(deadline: .now() + .milliseconds(250), repeating: .milliseconds(250))
        timer.setEventHandler { [weak self, weak session] in
            guard let self, let session else { return }
            var action: AdaptiveFramePacer.PacerAction?
            self.stateLock.lock()
            if self.activeSession?.id == session.id, session.state == .authenticated {
                action = session.pacer?.tick()
            }
            self.stateLock.unlock()
            if let action {
                self.applyPacerAction(action, for: session)
            }
        }

        stateLock.lock()
        guard activeSession?.id == session.id, session.state == .authenticated else {
            stateLock.unlock()
            timer.cancel()
            return
        }
        let previousTimer = session.pacerTimer
        session.pacerTimer = timer
        stateLock.unlock()

        previousTimer?.cancel()
        timer.resume()
    }

    private func recordPacerUserInput(for session: ClientSession) {
        guard config.enableAdaptiveFPS else { return }
        var action: AdaptiveFramePacer.PacerAction?
        stateLock.lock()
        if activeSession?.id == session.id, session.state == .authenticated {
            action = session.pacer?.recordUserInput()
        }
        stateLock.unlock()
        if let action {
            applyPacerAction(action, for: session)
        }
    }

    private func handleFrameActivity(changed: Bool, session: ClientSession) {
        guard config.enableAdaptiveFPS else { return }
        var action: AdaptiveFramePacer.PacerAction?
        stateLock.lock()
        if activeSession?.id == session.id, session.state == .authenticated {
            action = session.pacer?.recordFrameActivity(changed: changed)
        }
        stateLock.unlock()
        if let action {
            applyPacerAction(action, for: session)
        }
    }

    private func applyPacerAction(_ action: AdaptiveFramePacer.PacerAction, for session: ClientSession) {
        guard let encoder = getEncoder(for: session) else { return }
        if let targetFPS = action.targetFPS {
            encoder.setTargetFPS(targetFPS)
        }
        if action.refineStill {
            encoder.refineStill()
        }
    }

    // MARK: - Helpers

    private func ownVirtualDisplayIDs() -> Set<CGDirectDisplayID> {
        if displayManager.isVirtual {
            return [displayManager.activeDisplayID]
        }
        return []
    }

    private func sessionState(for session: ClientSession) -> SessionState {
        stateLock.lock()
        defer { stateLock.unlock() }
        return session.state
    }

    private func setSessionClosing(_ session: ClientSession) {
        stateLock.lock()
        session.state = .closing
        stateLock.unlock()
    }

    private func isSessionAuthenticated(_ session: ClientSession) -> Bool {
        stateLock.lock()
        defer { stateLock.unlock() }
        return activeSession?.id == session.id && session.state == .authenticated
    }

    private func isSessionClosingOrInactive(_ session: ClientSession) -> Bool {
        stateLock.lock()
        defer { stateLock.unlock() }
        let tracked = activeSession?.id == session.id || pendingSession?.id == session.id
        return !tracked || session.state == .closing
    }

    /// The active session's encoder, for tests that supply their own pictures.
    var activeEncoder: ScreenCaptureEncoder? {
        stateLock.lock()
        defer { stateLock.unlock() }
        return activeSession?.encoder
    }

    private func getEncoder(for session: ClientSession) -> ScreenCaptureEncoder? {
        stateLock.lock()
        defer { stateLock.unlock() }
        return session.encoder
    }

    private func serverCaps() -> Caps {
        var caps: Caps = [.h264, .hevc, .fps120, .windowGather, .clipboard, .curtain, .sessionTakeover, .cursorShape]
        if config.enableVirtualDisplay && VirtualDisplayManager.isSupported {
            caps.insert(.virtualDisplay)
        }
        if config.enableAudio {
            caps.insert(.audioPCM)
        }
        if touchController.isAvailable {
            caps.insert(.coreHIDTouch)
        }
        if screenLockedProvider() {
            caps.insert(.screenLocked)
        }
        if supportsDirectUnlock {
            caps.insert(.directUnlock)
        }
        if isARDConflictActive {
            caps.insert(.ardConflict)
        }
        stateLock.lock()
        if mediaSocket != nil { caps.insert(.udpMedia) }
        stateLock.unlock()
        return caps
    }

    private func randomBytes(count: Int) throws -> Data {
        var bytes = [UInt8](repeating: 0, count: count)
        let status = SecRandomCopyBytes(kSecRandomDefault, count, &bytes)
        guard status == errSecSuccess else {
            throw CompanionServerError.randomGenerationFailed(status)
        }
        return Data(bytes)
    }

    private func log(_ message: String) {
        onLog?(message)
    }
}
