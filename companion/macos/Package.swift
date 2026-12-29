// swift-tools-version: 5.9
// SPDX-License-Identifier: GPL-2.0-or-later

import PackageDescription

let package = Package(
    name: "MyVNCHost",
    platforms: [
        .macOS(.v14),
    ],
    products: [
        .library(name: "MyVNCHostCore", targets: ["MyVNCHostCore"]),
        .executable(name: "myvnc-host", targets: ["myvnc-host"]),
        .executable(name: "myvnc-power-helper", targets: ["myvnc-power-helper"]),
    ],
    targets: [
        .target(
            name: "CGVirtualDisplayBridge",
            publicHeadersPath: "include",
            linkerSettings: [
                .linkedFramework("CoreGraphics"),
                .linkedFramework("Foundation"),
            ]
        ),
        .target(
            name: "MyVNCHostCore",
            dependencies: ["CGVirtualDisplayBridge"],
            linkerSettings: [
                .linkedFramework("ScreenCaptureKit"),
                .linkedFramework("VideoToolbox"),
                .linkedFramework("CoreMedia"),
                .linkedFramework("CoreVideo"),
                .linkedFramework("AudioToolbox"),
                .linkedFramework("ApplicationServices"),
                .linkedFramework("Network"),
                .linkedFramework("Security"),
                .linkedFramework("CryptoKit"),
                .linkedFramework("AppKit"),
                .linkedFramework("IOKit"),
                .linkedFramework("ServiceManagement"),
            ]
        ),
        .executableTarget(
            name: "myvnc-host",
            dependencies: ["MyVNCHostCore"]
        ),
        .executableTarget(
            name: "myvnc-power-helper",
            dependencies: []
        ),
        .testTarget(
            name: "MyVNCHostTests",
            dependencies: ["MyVNCHostCore"]
        ),
    ]
)
