// SPDX-License-Identifier: GPL-2.0-or-later

import CryptoKit
import Foundation
import Network
import Security

public enum TLSIdentityError: Error, CustomStringConvertible {
    case randomGenerationFailed(OSStatus)
    case opensslFailed(step: String, status: Int32, stderr: String)
    case keychainCreationFailed(OSStatus)
    case importFailed(OSStatus)
    case missingIdentity
    case secIdentityCreationFailed

    public var description: String {
        switch self {
        case .randomGenerationFailed(let status):
            return "SecRandomCopyBytes failed with OSStatus \(status)"
        case .opensslFailed(let step, let status, let stderr):
            return "openssl \(step) failed (exit \(status)): \(stderr)"
        case .keychainCreationFailed(let status):
            return "SecKeychainCreate failed with OSStatus \(status)"
        case .importFailed(let status):
            return "SecPKCS12Import failed with OSStatus \(status)"
        case .missingIdentity:
            return "PKCS#12 archive did not contain a SecIdentity"
        case .secIdentityCreationFailed:
            return "sec_identity_create returned nil"
        }
    }
}

/// Self-signed ECDSA P-256 TLS 1.3 identity held in a temporary private keychain
/// so headless/SSH sessions and repeated launches never pollute login.keychain-db.
public final class TLSIdentity {
    public let secIdentity: sec_identity_t
    public let fingerprintSHA256: String
    public let fingerprintHexLower: String

    private var tempKeychain: SecKeychain?
    private var keychainPassword: [UInt8]
    private let tempDir: URL?
    private let lock = NSLock()
    private var cleanedUp = false

    private init(
        secIdentity: sec_identity_t,
        fingerprintSHA256: String,
        fingerprintHexLower: String,
        tempKeychain: SecKeychain,
        keychainPassword: [UInt8],
        tempDir: URL
    ) {
        self.secIdentity = secIdentity
        self.fingerprintSHA256 = fingerprintSHA256
        self.fingerprintHexLower = fingerprintHexLower
        self.tempKeychain = tempKeychain
        self.keychainPassword = keychainPassword
        self.tempDir = tempDir
    }

    deinit {
        cleanup()
    }

    public func cleanup() {
        lock.lock()
        defer { lock.unlock() }
        guard !cleanedUp else { return }
        cleanedUp = true

        if let kc = tempKeychain {
            SecKeychainDelete(kc)
            tempKeychain = nil
        }
        keychainPassword.removeAll()
        if let dir = tempDir {
            try? FileManager.default.removeItem(at: dir)
        }
    }

    /// Returns the ephemeral keychain's lock settings (for verification and diagnostics).
    public func keychainSettings() -> SecKeychainSettings? {
        lock.lock()
        defer { lock.unlock() }
        guard let kc = tempKeychain else { return nil }
        var settings = SecKeychainSettings(
            version: UInt32(SEC_KEYCHAIN_SETTINGS_VERS1),
            lockOnSleep: false,
            useLockInterval: false,
            lockInterval: 0
        )
        guard SecKeychainCopySettings(kc, &settings) == errSecSuccess else { return nil }
        return settings
    }

    /// Silently unlocks the ephemeral keychain if macOS ever locked it (for
    /// example via `security lock-keychain -a` or Fast User Switch). Never
    /// displays a Keychain password dialog.
    @discardableResult
    public func ensureUnlocked() -> OSStatus {
        lock.lock()
        defer { lock.unlock() }
        guard let kc = tempKeychain else { return errSecNoSuchKeychain }
        var status: SecKeychainStatus = 0
        if SecKeychainGetStatus(kc, &status) == errSecSuccess,
           (status & kSecUnlockStateStatus) != 0 {
            return errSecSuccess
        }
        return keychainPassword.withUnsafeBytes { rawPw in
            SecKeychainUnlock(kc, UInt32(rawPw.count), rawPw.baseAddress, true)
        }
    }

    /// Explicitly locks the ephemeral keychain so unit tests can verify silent recovery.
    @discardableResult
    public func lockForTesting() -> OSStatus {
        lock.lock()
        defer { lock.unlock() }
        guard let kc = tempKeychain else { return errSecNoSuchKeychain }
        return SecKeychainLock(kc)
    }

    public func makeTLSOptions() -> NWProtocolTLS.Options {
        ensureUnlocked()
        let options = NWProtocolTLS.Options()
        sec_protocol_options_set_local_identity(options.securityProtocolOptions, secIdentity)
        sec_protocol_options_set_min_tls_protocol_version(options.securityProtocolOptions, .TLSv13)
        sec_protocol_options_set_max_tls_protocol_version(options.securityProtocolOptions, .TLSv13)
        return options
    }

    public static func sanitizeCommonName(_ commonName: String) -> String {
        let filtered = commonName.unicodeScalars.filter { scalar in
            scalar != "/"
                && scalar != "\\"
                && scalar.properties.generalCategory != .control
                && scalar.properties.generalCategory != .lineSeparator
                && scalar.properties.generalCategory != .paragraphSeparator
        }
        let cleaned = String(String.UnicodeScalarView(filtered))
            .trimmingCharacters(in: .whitespaces)
        return cleaned.isEmpty ? "MyVNC Companion" : cleaned
    }

    public static func generate(commonName: String = "MyVNC Companion") throws -> TLSIdentity {
        return try loadOrGenerate(in: nil, commonName: commonName)
    }

    /// Loads an existing ECDSA P-256 identity from `persistDir` (if present and
    /// not expiring within 24 hours), or generates a new one there so the host's
    /// TOFU SHA-256 fingerprint stays stable across app restarts. When
    /// `persistDir` is nil, a fresh ephemeral identity is created.
    public static func loadOrGenerate(
        in persistDir: URL?,
        commonName: String = "MyVNC Companion"
    ) throws -> TLSIdentity {
        try retryingImport { try loadOrGenerateOnce(in: persistDir, commonName: commonName) }
    }

    /// macOS now and then reports a successful import without the identity. A new
    /// keychain gets it; without another try, sharing would not start.
    static func retryingImport<T>(attempts: Int = 3, _ body: () throws -> T) throws -> T {
        for _ in 1..<attempts {
            do {
                return try body()
            } catch TLSIdentityError.missingIdentity {
                Thread.sleep(forTimeInterval: 0.2)
            }
        }
        return try body()
    }

    private static func loadOrGenerateOnce(in persistDir: URL?, commonName: String) throws -> TLSIdentity {
        let fm = FileManager.default
        let dir = fm.temporaryDirectory.appendingPathComponent("myvnc-tls-\(UUID().uuidString)", isDirectory: true)
        try fm.createDirectory(
            at: dir,
            withIntermediateDirectories: true,
            attributes: [.posixPermissions: 0o700]
        )

        var keepDirForKeychain = false
        defer {
            if !keepDirForKeychain {
                try? fm.removeItem(at: dir)
            }
        }

        let keyURL: URL
        let certURL: URL
        var removeKeyAndCert = true
        if let persistDir {
            try fm.createDirectory(
                at: persistDir,
                withIntermediateDirectories: true,
                attributes: [.posixPermissions: 0o700]
            )
            keyURL = persistDir.appendingPathComponent("key.pem")
            certURL = persistDir.appendingPathComponent("cert.pem")
            removeKeyAndCert = false
        } else {
            keyURL = dir.appendingPathComponent("key.pem")
            certURL = dir.appendingPathComponent("cert.pem")
        }
        let derURL = dir.appendingPathComponent("cert.der")
        let p12URL = dir.appendingPathComponent("identity.p12")
        let keychainURL = dir.appendingPathComponent("ephemeral.keychain-db")

        let p12Pass = try randomHex(byteCount: 16)
        let kcPass = try randomHex(byteCount: 16)
        defer {
            if removeKeyAndCert {
                try? fm.removeItem(at: keyURL)
                try? fm.removeItem(at: certURL)
            }
            try? fm.removeItem(at: derURL)
            try? fm.removeItem(at: p12URL)
        }

        var reuseExisting = false
        if !removeKeyAndCert,
           fm.fileExists(atPath: keyURL.path),
           fm.fileExists(atPath: certURL.path) {
            if (try? runOpenSSL(
                step: "x509-checkend",
                arguments: ["x509", "-checkend", "86400", "-noout", "-in", certURL.path]
            )) != nil {
                reuseExisting = true
            }
        }

        if !reuseExisting {
            try runOpenSSL(
                step: "ecparam",
                arguments: ["ecparam", "-name", "prime256v1", "-genkey", "-noout", "-out", keyURL.path]
            )
            try? fm.setAttributes([.posixPermissions: 0o600], ofItemAtPath: keyURL.path)
            let safeName = sanitizeCommonName(commonName)
            let validityDays = removeKeyAndCert ? "365" : "3650"
            try runOpenSSL(
                step: "req",
                arguments: [
                    "req", "-new", "-x509",
                    "-key", keyURL.path,
                    "-out", certURL.path,
                    "-days", validityDays,
                    "-subj", "/CN=\(safeName)",
                ]
            )
        }
        try runOpenSSL(
            step: "x509",
            arguments: ["x509", "-in", certURL.path, "-outform", "DER", "-out", derURL.path]
        )
        try runOpenSSL(
            step: "pkcs12",
            arguments: [
                "pkcs12", "-export",
                "-inkey", keyURL.path,
                "-in", certURL.path,
                "-out", p12URL.path,
                "-passout", "env:MYVNC_P12_PASS",
            ],
            extraEnv: ["MYVNC_P12_PASS": p12Pass]
        )

        let derData = try Data(contentsOf: derURL)
        let digest = Array(SHA256.hash(data: derData))
        let hexLower = digest.map { String(format: "%02x", $0) }.joined()
        let fingerprintColon = digest.map { String(format: "%02X", $0) }.joined(separator: ":")

        let p12Data = try Data(contentsOf: p12URL)

        // Headless helper must never display modal macOS Keychain password prompts.
        SecKeychainSetUserInteractionAllowed(false)

        var createdKeychain: SecKeychain?
        let pwBytes = Array(kcPass.utf8)
        let kcStatus: OSStatus = keychainURL.path.withCString { pathPtr in
            pwBytes.withUnsafeBytes { rawPw in
                SecKeychainCreate(pathPtr, UInt32(rawPw.count), rawPw.baseAddress, false, nil, &createdKeychain)
            }
        }
        guard kcStatus == errSecSuccess, let keychain = createdKeychain else {
            throw TLSIdentityError.keychainCreationFailed(kcStatus)
        }

        // Disable macOS's default 5-minute idle auto-lock and sleep auto-lock on
        // the ephemeral keychain; otherwise TLS 1.3 handshakes fail with -9858
        // (and prompt for the random in-memory password) after 5 minutes.
        var kcSettings = SecKeychainSettings(
            version: UInt32(SEC_KEYCHAIN_SETTINGS_VERS1),
            lockOnSleep: false,
            useLockInterval: false,
            lockInterval: UInt32(INT32_MAX)
        )
        _ = SecKeychainSetSettings(keychain, &kcSettings)

        var imported = false
        defer {
            if !imported {
                SecKeychainDelete(keychain)
            }
        }

        let importOptions: [String: Any] = [
            kSecImportExportPassphrase as String: p12Pass,
            kSecImportExportKeychain as String: keychain,
        ]
        var rawItems: CFArray?
        let importStatus = SecPKCS12Import(p12Data as CFData, importOptions as CFDictionary, &rawItems)
        guard importStatus == errSecSuccess else {
            throw TLSIdentityError.importFailed(importStatus)
        }

        guard let items = rawItems as? [[String: Any]],
              let first = items.first,
              let identityObj = first[kSecImportItemIdentity as String],
              CFGetTypeID(identityObj as CFTypeRef) == SecIdentityGetTypeID() else {
            throw TLSIdentityError.missingIdentity
        }

        let secIdentityRef = unsafeBitCast(identityObj as AnyObject, to: SecIdentity.self)
        guard let nwIdentity = sec_identity_create(secIdentityRef) else {
            throw TLSIdentityError.secIdentityCreationFailed
        }

        imported = true
        keepDirForKeychain = true
        return TLSIdentity(
            secIdentity: nwIdentity,
            fingerprintSHA256: fingerprintColon,
            fingerprintHexLower: hexLower,
            tempKeychain: keychain,
            keychainPassword: pwBytes,
            tempDir: dir
        )
    }

    private static func randomHex(byteCount: Int) throws -> String {
        var bytes = [UInt8](repeating: 0, count: byteCount)
        let status = SecRandomCopyBytes(kSecRandomDefault, byteCount, &bytes)
        guard status == errSecSuccess else {
            throw TLSIdentityError.randomGenerationFailed(status)
        }
        return bytes.map { String(format: "%02x", $0) }.joined()
    }

    private static func runOpenSSL(
        step: String,
        arguments: [String],
        extraEnv: [String: String] = [:]
    ) throws {
        let process = Process()
        process.executableURL = URL(fileURLWithPath: "/usr/bin/openssl")
        process.arguments = arguments

        var env = ProcessInfo.processInfo.environment
        for (k, v) in extraEnv {
            env[k] = v
        }
        process.environment = env

        let stderrPipe = Pipe()
        process.standardOutput = FileHandle.nullDevice
        process.standardError = stderrPipe

        try process.run()
        let stderrData = stderrPipe.fileHandleForReading.readDataToEndOfFile()
        process.waitUntilExit()

        guard process.terminationStatus == 0 else {
            let errText = String(data: stderrData, encoding: .utf8)?
                .trimmingCharacters(in: .whitespacesAndNewlines) ?? ""
            throw TLSIdentityError.opensslFailed(step: step, status: process.terminationStatus, stderr: errText)
        }
    }
}
