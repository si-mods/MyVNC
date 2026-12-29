// SPDX-License-Identifier: GPL-2.0-or-later

import AppKit

/// Reads the system-wide cursor so that clients can draw it at their own
/// pointer instead of seeing a delayed copy in the video.
public final class CursorCapture {
    private typealias SeedFunction = @convention(c) () -> Int32

    /// Private WindowServer counter that advances when the cursor changes. It
    /// only saves work: without it, or if it misses a change, the cursor is
    /// still read again every `maxAge`.
    private static let seedFunction: SeedFunction? = {
        guard let symbol = dlsym(UnsafeMutableRawPointer(bitPattern: -2), "CGSCurrentCursorSeed") else { return nil }
        return unsafeBitCast(symbol, to: SeedFunction.self)
    }()
    private static let maxAge: UInt64 = 250_000_000

    private var cached: CursorShape?
    private var cachedSeed: Int32?
    private var cachedScale: Double = 0
    private var readAt: UInt64 = 0

    public init() {}

    /// The current cursor at `scale` pixels per point, or nil when macOS does
    /// not provide it. Not thread-safe.
    public func current(scale: Double) -> CursorShape? {
        let seed = Self.seedFunction?()
        let now = DispatchTime.now().uptimeNanoseconds
        if let cached, let seed, seed == cachedSeed, scale == cachedScale, now - readAt < Self.maxAge {
            return cached
        }
        // Deprecated, and nil in some future macOS: the caller then leaves the
        // cursor in the video.
        guard let cursor = NSCursor.currentSystem else { return nil }
        cached = Self.shape(image: cursor.image, hotSpot: cursor.hotSpot, scale: scale)
        cachedSeed = seed
        cachedScale = scale
        readAt = now
        return cached
    }

    /// Renders a cursor image at `scale`, shrunk if needed to the protocol's
    /// maximum size.
    public static func shape(image: NSImage, hotSpot: NSPoint, scale: Double) -> CursorShape? {
        let size = image.size
        guard size.width > 0, size.height > 0, scale > 0 else { return nil }
        let limit = Double(WireConstants.maxCursorSize)
        let k = min(scale, limit / size.width, limit / size.height)
        let width = min(max(Int((size.width * k).rounded()), 1), WireConstants.maxCursorSize)
        let height = min(max(Int((size.height * k).rounded()), 1), WireConstants.maxCursorSize)

        var rect = CGRect(x: 0, y: 0, width: width, height: height)
        guard let cgImage = image.cgImage(forProposedRect: &rect, context: nil, hints: nil),
              let context = CGContext(
                  data: nil,
                  width: width,
                  height: height,
                  bitsPerComponent: 8,
                  bytesPerRow: width * 4,
                  space: CGColorSpace(name: CGColorSpace.sRGB) ?? CGColorSpaceCreateDeviceRGB(),
                  bitmapInfo: CGImageAlphaInfo.premultipliedLast.rawValue
              ) else { return nil }
        context.interpolationQuality = .high
        context.draw(cgImage, in: CGRect(x: 0, y: 0, width: width, height: height))
        guard let data = context.data else { return nil }

        return CursorShape(
            width: UInt16(width),
            height: UInt16(height),
            hotX: UInt16(min(max(Int((hotSpot.x * k).rounded()), 0), width - 1)),
            hotY: UInt16(min(max(Int((hotSpot.y * k).rounded()), 0), height - 1)),
            pixels: Data(bytes: data, count: width * height * 4)
        )
    }
}
