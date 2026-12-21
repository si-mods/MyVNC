// swift-tools-version: 5.9

import PackageDescription

let package = Package(
    name: "MyVNCHost",
    platforms: [
        .macOS(.v14),
    ],
    products: [
        .library(name: "MyVNCHostCore", targets: ["MyVNCHostCore"]),
        .executable(name: "myvnc-host", targets: ["myvnc-host"]),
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
            ]
        ),
        .executableTarget(
            name: "myvnc-host",
            dependencies: ["MyVNCHostCore"]
        ),
        .testTarget(
            name: "MyVNCHostTests",
            dependencies: ["MyVNCHostCore"]
        ),
    ]
)
