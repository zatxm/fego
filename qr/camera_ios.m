#import <AVFoundation/AVFoundation.h>
#import <UIKit/UIKit.h>
#include "_cgo_export.h"

// Camera state and sample callbacks are serialized away from UIKit.
static dispatch_queue_t cameraQueue;
@interface FegoScanner : NSObject <AVCaptureVideoDataOutputSampleBufferDelegate>
@property(nonatomic) long long token;
@property(nonatomic, strong) AVCaptureSession *session;
@property(nonatomic, strong) AVCaptureDevice *device;
@property(nonatomic, strong) AVCaptureVideoDataOutput *output;
@property(nonatomic) int rotation;
@property(nonatomic) BOOL front;
@end
static FegoScanner *currentScanner;

@implementation FegoScanner
- (void)light:(BOOL)on {
    AVCaptureTorchMode mode = on ? AVCaptureTorchModeOn : AVCaptureTorchModeOff;
    if ([self.device isTorchModeSupported:mode] && [self.device lockForConfiguration:NULL]) {
        self.device.torchMode = mode;
        [self.device unlockForConfiguration];
    }
}
- (void)stop {
    if (currentScanner != self) return;
    [NSNotificationCenter.defaultCenter removeObserver:self];
    [self.output setSampleBufferDelegate:nil queue:NULL];
    [self light:NO];
    [self.session stopRunning];
    dispatch_async(dispatch_get_main_queue(), ^{ [UIDevice.currentDevice endGeneratingDeviceOrientationNotifications]; });
    currentScanner = nil;
}
- (void)background:(NSNotification *)note {
    dispatch_async(cameraQueue, ^{
        [self stop];
        fe_qr_status(self.token, -2, 0);
    });
}
- (void)failed:(NSNotification *)note {
    dispatch_async(cameraQueue, ^{
        [self stop];
        fe_qr_status(self.token, 0, 0);
    });
}
- (void)orientation:(NSNotification *)note {
    dispatch_async(dispatch_get_main_queue(), ^{
        UIDeviceOrientation o = UIDevice.currentDevice.orientation;
        dispatch_async(cameraQueue, ^{
            if (o == UIDeviceOrientationPortrait) self.rotation = self.front ? 270 : 90;
            if (o == UIDeviceOrientationPortraitUpsideDown) self.rotation = self.front ? 90 : 270;
            if (o == UIDeviceOrientationLandscapeLeft) self.rotation = 0;
            if (o == UIDeviceOrientationLandscapeRight) self.rotation = 180;
        });
    });
}
- (void)start:(int)index {
    if (currentScanner != self) return;
    NSArray *all = [AVCaptureDeviceDiscoverySession discoverySessionWithDeviceTypes:@[AVCaptureDeviceTypeBuiltInWideAngleCamera]
        mediaType:AVMediaTypeVideo position:AVCaptureDevicePositionUnspecified].devices;
    NSMutableArray<AVCaptureDevice *> *ordered = [NSMutableArray array];
    for (AVCaptureDevice *d in all) {
        if (d.position == AVCaptureDevicePositionBack) [ordered insertObject:d atIndex:0];
        else [ordered addObject:d];
    }
    if (!ordered.count) { [self failed:nil]; return; }
    self.device = ordered[index % ordered.count];
    self.front = self.device.position == AVCaptureDevicePositionFront;
    self.rotation = self.front ? 270 : 90;
    [self orientation:nil];
    AVCaptureDeviceInput *input = [AVCaptureDeviceInput deviceInputWithDevice:self.device error:NULL];
    self.session = [[AVCaptureSession alloc] init];
    if (!input || ![self.session canAddInput:input]) { [self failed:nil]; return; }
    [self.session addInput:input];
    if ([self.session canSetSessionPreset:AVCaptureSessionPreset1280x720])
        self.session.sessionPreset = AVCaptureSessionPreset1280x720;
    self.output = [[AVCaptureVideoDataOutput alloc] init];
    self.output.alwaysDiscardsLateVideoFrames = YES;
    self.output.videoSettings = @{(__bridge NSString *)kCVPixelBufferPixelFormatTypeKey:@(kCVPixelFormatType_420YpCbCr8BiPlanarFullRange)};
    if (![self.session canAddOutput:self.output]) { [self failed:nil]; return; }
    [self.session addOutput:self.output];
    [self.output setSampleBufferDelegate:self queue:cameraQueue];
    [NSNotificationCenter.defaultCenter addObserver:self selector:@selector(failed:) name:AVCaptureSessionRuntimeErrorNotification object:self.session];
    [NSNotificationCenter.defaultCenter addObserver:self selector:@selector(failed:) name:AVCaptureSessionWasInterruptedNotification object:self.session];
    [self.session startRunning];
    if (!self.session.running) { [self failed:nil]; return; }
    fe_qr_status(self.token, (int)ordered.count, self.device.hasTorch);
}
- (void)captureOutput:(AVCaptureOutput *)output didOutputSampleBuffer:(CMSampleBufferRef)sample fromConnection:(AVCaptureConnection *)connection {
    CVPixelBufferRef p = CMSampleBufferGetImageBuffer(sample);
    if (!p || !CVPixelBufferIsPlanar(p) || CVPixelBufferLockBaseAddress(p, kCVPixelBufferLock_ReadOnly)) return;
    size_t stride = CVPixelBufferGetBytesPerRowOfPlane(p, 0), height = CVPixelBufferGetHeightOfPlane(p, 0);
    fe_qr_frame(self.token, CVPixelBufferGetBaseAddressOfPlane(p, 0), stride*height,
                (int)CVPixelBufferGetWidthOfPlane(p, 0), (int)height, (int)stride, self.rotation);
    CVPixelBufferUnlockBaseAddress(p, kCVPixelBufferLock_ReadOnly);
}
@end

int fe_camera_control(long long token, int action) {
    static dispatch_once_t once;
    dispatch_once(&once, ^{ cameraQueue = dispatch_queue_create("org.fego.qr", DISPATCH_QUEUE_SERIAL); });
    dispatch_async(cameraQueue, ^{
        if (action < 0) {
            if (currentScanner.token != token) return;
            if (action == -1) [currentScanner stop];
            else [currentScanner light:action == -3];
            return;
        }
        [currentScanner stop];
        if (![NSBundle.mainBundle objectForInfoDictionaryKey:@"NSCameraUsageDescription"]) {
            fe_qr_status(token, -1, 0);
            return;
        }
        FegoScanner *scanner = [FegoScanner new];
        currentScanner = scanner;
        scanner.token = token;
        [NSNotificationCenter.defaultCenter addObserver:scanner selector:@selector(background:) name:UIApplicationDidEnterBackgroundNotification object:nil];
        [NSNotificationCenter.defaultCenter addObserver:scanner selector:@selector(orientation:) name:UIDeviceOrientationDidChangeNotification object:nil];
        dispatch_async(dispatch_get_main_queue(), ^{
            [UIDevice.currentDevice beginGeneratingDeviceOrientationNotifications];
            if (UIApplication.sharedApplication.applicationState == UIApplicationStateBackground) {
                [scanner background:nil];
                return;
            }
            [AVCaptureDevice requestAccessForMediaType:AVMediaTypeVideo completionHandler:^(BOOL granted){
                dispatch_async(cameraQueue, ^{
                    if (scanner != currentScanner) return;
                    if (granted) [scanner start:action];
                    else { [scanner stop]; fe_qr_status(token, -1, 0); }
                });
            }];
        });
    });
    return 1;
}
