// SPDX-License-Identifier: GPL-2.0-or-later

#import "CGVirtualDisplayBridge.h"
#import <dispatch/dispatch.h>
#import <math.h>
#import <stdatomic.h>

// Lightweight protocol declarations mirroring the private CGVirtualDisplay API
// so ARC compiles cleanly without linking against private headers or symbols.

@protocol MVVirtualDisplayDescriptorProto <NSObject>
@property (retain, nonatomic) NSString *name;
@property (nonatomic) unsigned int maxPixelsWide;
@property (nonatomic) unsigned int maxPixelsHigh;
@property (nonatomic) CGSize sizeInMillimeters;
@property (nonatomic) unsigned int serialNum;
@property (nonatomic) unsigned int productID;
@property (nonatomic) unsigned int vendorID;
@property (retain, nonatomic) dispatch_queue_t queue;
@optional
@property (nonatomic) CGPoint redPrimary;
@property (nonatomic) CGPoint greenPrimary;
@property (nonatomic) CGPoint bluePrimary;
@property (nonatomic) CGPoint whitePoint;
@end

@protocol MVVirtualDisplayModeProto <NSObject>
- (nullable instancetype)initWithWidth:(unsigned int)width
                                height:(unsigned int)height
                           refreshRate:(double)refreshRate;
@end

@protocol MVVirtualDisplaySettingsProto <NSObject>
@property (retain, nonatomic) NSArray<id> *modes;
@property (nonatomic) unsigned int hiDPI;
@end

@protocol MVVirtualDisplayProto <NSObject>
@property (readonly, nonatomic) CGDirectDisplayID displayID;
- (nullable instancetype)initWithDescriptor:(id)descriptor;
- (BOOL)applySettings:(id)settings;
@end

static _Atomic uint32_t gNextSerialNum = 1;

static CGSize MVComputePhysicalSizeMM(uint32_t pixelW, uint32_t pixelH, double scale) {
    // Approximate ~110 logical PPI (~220 PPI at 2x Retina), clamped sensibly.
    double safeScale = (scale >= 1.0 && scale <= 4.0) ? scale : 1.0;
    double logicalW = (double)pixelW / safeScale;
    double logicalH = (double)pixelH / safeScale;
    double widthMM = (logicalW / 110.0) * 25.4;
    double heightMM = (logicalH / 110.0) * 25.4;
    if (widthMM < 100.0) {
        widthMM = 100.0;
    }
    if (heightMM < 75.0) {
        heightMM = 75.0;
    }
    return CGSizeMake(widthMM, heightMM);
}

static id _Nullable MVBuildSettings(uint32_t pixelW, uint32_t pixelH, double scale, double hz) {
    Class modeClass = NSClassFromString(@"CGVirtualDisplayMode");
    Class settingsClass = NSClassFromString(@"CGVirtualDisplaySettings");
    if (!modeClass || !settingsClass) {
        return nil;
    }

    double safeScale = (scale >= 1.0 && scale <= 4.0) ? scale : 1.0;
    double safeHz = (hz >= 24.0 && hz <= 240.0) ? hz : 60.0;
    BOOL useHiDPI = (safeScale >= 1.5);

    unsigned int logicalW = useHiDPI ? (unsigned int)llround((double)pixelW / safeScale) : pixelW;
    unsigned int logicalH = useHiDPI ? (unsigned int)llround((double)pixelH / safeScale) : pixelH;
    if (logicalW < 320) {
        logicalW = 320;
    }
    if (logicalH < 240) {
        logicalH = 240;
    }

    NSMutableArray<id> *modes = [NSMutableArray arrayWithCapacity:2];

    id<MVVirtualDisplayModeProto> primaryAlloc = (id<MVVirtualDisplayModeProto>)[modeClass alloc];
    id<MVVirtualDisplayModeProto> primaryMode = [primaryAlloc initWithWidth:logicalW
                                                                     height:logicalH
                                                                refreshRate:safeHz];
    if (primaryMode) {
        [modes addObject:primaryMode];
    }

    if (useHiDPI && (logicalW != pixelW || logicalH != pixelH)) {
        id<MVVirtualDisplayModeProto> nativeAlloc = (id<MVVirtualDisplayModeProto>)[modeClass alloc];
        id<MVVirtualDisplayModeProto> nativeMode = [nativeAlloc initWithWidth:pixelW
                                                                       height:pixelH
                                                                  refreshRate:safeHz];
        if (nativeMode) {
            [modes addObject:nativeMode];
        }
    }

    if (modes.count == 0) {
        return nil;
    }

    id<MVVirtualDisplaySettingsProto> settings = (id<MVVirtualDisplaySettingsProto>)[[settingsClass alloc] init];
    if (!settings) {
        return nil;
    }
    settings.modes = modes;
    if ([settings respondsToSelector:@selector(setHiDPI:)]) {
        settings.hiDPI = useHiDPI ? 1u : 0u;
    }
    return settings;
}

@implementation MVVirtualDisplayHandle {
    id<MVVirtualDisplayProto> _Nullable _virtualDisplay;
    dispatch_queue_t _Nullable _queue;
    uint32_t _maxPixelW;
    uint32_t _maxPixelH;
    CGDirectDisplayID _displayID;
}

+ (BOOL)isSupported {
    return (NSClassFromString(@"CGVirtualDisplayDescriptor") != Nil &&
            NSClassFromString(@"CGVirtualDisplayMode") != Nil &&
            NSClassFromString(@"CGVirtualDisplaySettings") != Nil &&
            NSClassFromString(@"CGVirtualDisplay") != Nil);
}

- (nullable instancetype)initWithWidth:(uint32_t)pixelW
                                height:(uint32_t)pixelH
                                 scale:(double)scale
                           refreshRate:(double)hz
                                  name:(NSString *)name {
    self = [super init];
    if (!self) {
        return nil;
    }

    _displayID = kCGNullDirectDisplay;

    if (![MVVirtualDisplayHandle isSupported] || pixelW == 0 || pixelH == 0) {
        return nil;
    }

    Class descClass = NSClassFromString(@"CGVirtualDisplayDescriptor");
    Class displayClass = NSClassFromString(@"CGVirtualDisplay");
    if (!descClass || !displayClass) {
        return nil;
    }

    id<MVVirtualDisplayDescriptorProto> desc = (id<MVVirtualDisplayDescriptorProto>)[[descClass alloc] init];
    if (!desc) {
        return nil;
    }

    _queue = dispatch_queue_create("com.myvnc.host.virtual-display", DISPATCH_QUEUE_SERIAL);
    desc.name = name.length > 0 ? name : @"MyVNC Virtual Display";
    desc.maxPixelsWide = pixelW;
    desc.maxPixelsHigh = pixelH;
    desc.sizeInMillimeters = MVComputePhysicalSizeMM(pixelW, pixelH, scale);
    desc.vendorID = 0x4D56u; // "MV"
    desc.productID = 0x0001u;
    desc.serialNum = atomic_fetch_add(&gNextSerialNum, 1);
    desc.queue = _queue;

    if ([desc respondsToSelector:@selector(setRedPrimary:)]) {
        desc.redPrimary = CGPointMake(0.64, 0.33);
    }
    if ([desc respondsToSelector:@selector(setGreenPrimary:)]) {
        desc.greenPrimary = CGPointMake(0.30, 0.60);
    }
    if ([desc respondsToSelector:@selector(setBluePrimary:)]) {
        desc.bluePrimary = CGPointMake(0.15, 0.06);
    }
    if ([desc respondsToSelector:@selector(setWhitePoint:)]) {
        desc.whitePoint = CGPointMake(0.3127, 0.3290);
    }

    id<MVVirtualDisplayProto> displayAlloc = (id<MVVirtualDisplayProto>)[displayClass alloc];
    id<MVVirtualDisplayProto> display = [displayAlloc initWithDescriptor:desc];
    if (!display) {
        return nil;
    }

    id settings = MVBuildSettings(pixelW, pixelH, scale, hz);
    if (!settings || ![display applySettings:settings]) {
        return nil;
    }

    _virtualDisplay = display;
    _maxPixelW = pixelW;
    _maxPixelH = pixelH;
    _displayID = display.displayID;

    if (_displayID == kCGNullDirectDisplay) {
        _virtualDisplay = nil;
        return nil;
    }

    return self;
}

- (BOOL)applyWidth:(uint32_t)pixelW
            height:(uint32_t)pixelH
             scale:(double)scale
       refreshRate:(double)hz {
    if (!_virtualDisplay || pixelW == 0 || pixelH == 0) {
        return NO;
    }
    if (pixelW > _maxPixelW || pixelH > _maxPixelH) {
        return NO;
    }
    id settings = MVBuildSettings(pixelW, pixelH, scale, hz);
    if (!settings) {
        return NO;
    }
    if (![_virtualDisplay applySettings:settings]) {
        return NO;
    }
    _displayID = _virtualDisplay.displayID;
    return (_displayID != kCGNullDirectDisplay);
}

- (CGDirectDisplayID)displayID {
    return _displayID;
}

- (void)invalidate {
    _virtualDisplay = nil;
    _displayID = kCGNullDirectDisplay;
    _maxPixelW = 0;
    _maxPixelH = 0;
}

- (void)dealloc {
    [self invalidate];
}

@end
