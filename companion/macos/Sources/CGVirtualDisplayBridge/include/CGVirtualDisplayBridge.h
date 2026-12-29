// SPDX-License-Identifier: GPL-2.0-or-later

#import <Foundation/Foundation.h>
#import <CoreGraphics/CoreGraphics.h>

NS_ASSUME_NONNULL_BEGIN

/// Objective-C wrapper around macOS private CGVirtualDisplay classes resolved
/// dynamically at runtime via NSClassFromString so no private SDK headers are needed.
@interface MVVirtualDisplayHandle : NSObject

/// Returns YES if the required CGVirtualDisplay runtime classes exist on this macOS version.
+ (BOOL)isSupported;

/// Creates and applies a virtual display with the requested backing pixel size,
/// HiDPI scale factor, refresh rate in Hz, and human-readable display name.
/// Returns nil if the private API is unavailable or creation fails.
- (nullable instancetype)initWithWidth:(uint32_t)pixelW
                                height:(uint32_t)pixelH
                                 scale:(double)scale
                           refreshRate:(double)hz
                                  name:(NSString *)name;

/// Reconfigures the active virtual display mode. Returns NO if the new geometry
/// exceeds the descriptor bounds or CoreGraphics rejects the settings.
- (BOOL)applyWidth:(uint32_t)pixelW
            height:(uint32_t)pixelH
             scale:(double)scale
       refreshRate:(double)hz;

/// The CoreGraphics display identifier, or kCGNullDirectDisplay after invalidation.
@property (nonatomic, readonly) CGDirectDisplayID displayID;

/// Tears down the underlying virtual display immediately.
- (void)invalidate;

@end

NS_ASSUME_NONNULL_END
