package org.fego;

import android.Manifest;
import android.content.Context;
import android.content.pm.PackageManager;
import android.graphics.ImageFormat;
import android.hardware.camera2.*;
import android.hardware.camera2.params.StreamConfigurationMap;
import android.media.Image;
import android.media.ImageReader;
import android.os.*;
import android.util.Size;
import java.util.ArrayList;
import java.util.Collections;

// Camera2 owns the image buffers. Only the luma plane is borrowed during frame().
final class FegoCamera {
  static final int PERMISSION = 0x4643;
  private static native void status(long id, int count, int flash);
  private static native void frame(long id, java.nio.ByteBuffer data, int w, int h, int stride, int rotation);

  private final FegoActivity app;
  private final long id;
  private final int index;
  private final HandlerThread worker = new HandlerThread("Fego QR");
  private Handler frames;
  private ImageReader reader;
  private CameraDevice device;
  private CameraCaptureSession session;
  private CaptureRequest.Builder request;
  private boolean waiting, closed;
  private int orientation, count;
  private boolean front, flash, continuousFocus;
  private long next;

  private FegoCamera(FegoActivity app, long id, int index) {
    this.app = app;
    this.id = id;
    this.index = index;
  }

  static void control(FegoActivity app, long id, int action) {
    FegoCamera camera = app.camera;
    if (action < 0) {
      if (camera != null && camera.id == id) {
        if (action == -1) camera.close(1);
        else camera.repeat(action == -3);
      }
      return;
    }
    if (camera != null) camera.close(-2);
    if (app.isFinishing() || app.isDestroyed() || !app.hasWindowFocus()) {
      status(id, -2, 0);
      return;
    }
    camera = app.camera = new FegoCamera(app, id, action);
    if (app.checkSelfPermission(Manifest.permission.CAMERA) == PackageManager.PERMISSION_GRANTED) {
      camera.open();
    } else {
      camera.waiting = true;
      app.requestPermissions(new String[]{Manifest.permission.CAMERA}, PERMISSION);
    }
  }

  void permission(int[] results) {
    if (!waiting || closed) return;
    waiting = false;
    if (results.length == 0 || results[0] != PackageManager.PERMISSION_GRANTED) close(-1);
    else open();
  }

  private void open() {
    try {
      CameraManager manager = (CameraManager) app.getSystemService(Context.CAMERA_SERVICE);
      ArrayList<String> ids = new ArrayList<>();
      for (String key : manager.getCameraIdList()) {
        CameraCharacteristics c = manager.getCameraCharacteristics(key);
        StreamConfigurationMap map = c.get(CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP);
        if (map == null || map.getOutputSizes(ImageFormat.YUV_420_888) == null) continue;
        Integer facing = c.get(CameraCharacteristics.LENS_FACING);
        if (facing != null && facing == CameraCharacteristics.LENS_FACING_BACK) ids.add(0, key);
        else ids.add(key);
      }
      count = ids.size();
      if (count == 0) { close(0); return; }
      String key = ids.get(index % count);
      CameraCharacteristics c = manager.getCameraCharacteristics(key);
      front = Integer.valueOf(CameraCharacteristics.LENS_FACING_FRONT).equals(c.get(CameraCharacteristics.LENS_FACING));
      flash = Boolean.TRUE.equals(c.get(CameraCharacteristics.FLASH_INFO_AVAILABLE));
      orientation = c.get(CameraCharacteristics.SENSOR_ORIENTATION);
      int[] modes = c.get(CameraCharacteristics.CONTROL_AF_AVAILABLE_MODES);
      if (modes != null) for (int mode : modes) {
        if (mode == CaptureRequest.CONTROL_AF_MODE_CONTINUOUS_PICTURE) continuousFocus = true;
      }
      Size size = null;
      for (Size s : c.get(CameraCharacteristics.SCALER_STREAM_CONFIGURATION_MAP).getOutputSizes(ImageFormat.YUV_420_888)) {
        if (s.getWidth() > 1920 || s.getHeight() > 1080) continue;
        if (size == null || Math.abs(s.getHeight() - 720) < Math.abs(size.getHeight() - 720)) size = s;
      }
      if (size == null) { close(0); return; }
      worker.start();
      frames = new Handler(worker.getLooper());
      reader = ImageReader.newInstance(size.getWidth(), size.getHeight(), ImageFormat.YUV_420_888, 2);
      reader.setOnImageAvailableListener(this::image, frames);
      manager.openCamera(key, new CameraDevice.StateCallback() {
        public void onOpened(CameraDevice d) {
          if (closed) { d.close(); return; }
          device = d;
          configure();
        }
        public void onDisconnected(CameraDevice d) { d.close(); close(0); }
        public void onError(CameraDevice d, int code) { d.close(); close(0); }
      }, new Handler(Looper.getMainLooper()));
    } catch (SecurityException e) {
      close(-1);
    } catch (CameraAccessException | RuntimeException e) {
      close(0);
    }
  }

  private void configure() {
    try {
      request = device.createCaptureRequest(CameraDevice.TEMPLATE_PREVIEW);
      request.addTarget(reader.getSurface());
      if (continuousFocus) request.set(CaptureRequest.CONTROL_AF_MODE, CaptureRequest.CONTROL_AF_MODE_CONTINUOUS_PICTURE);
      device.createCaptureSession(Collections.singletonList(reader.getSurface()),
          new CameraCaptureSession.StateCallback() {
            public void onConfigured(CameraCaptureSession s) {
              if (closed) { s.close(); return; }
              session = s;
              repeat(false);
              if (!closed) status(id, count, flash ? 1 : 0);
            }
            public void onConfigureFailed(CameraCaptureSession s) { s.close(); close(0); }
          }, new Handler(Looper.getMainLooper()));
    } catch (CameraAccessException | RuntimeException e) {
      close(0);
    }
  }

  private void repeat(boolean light) {
    if (closed || session == null) return;
    try {
      if (flash) request.set(CaptureRequest.FLASH_MODE,
          light ? CaptureRequest.FLASH_MODE_TORCH : CaptureRequest.FLASH_MODE_OFF);
      session.setRepeatingRequest(request.build(), null, frames);
    } catch (CameraAccessException | RuntimeException e) {
      close(0);
    }
  }

  private void image(ImageReader source) {
    try (Image img = source.acquireLatestImage()) {
      long now = SystemClock.uptimeMillis();
      if (img == null || now < next) return;
      next = now + 110;
      Image.Plane y = img.getPlanes()[0];
      int degrees = app.getWindowManager().getDefaultDisplay().getRotation() * 90;
      int angle = (orientation + (front ? degrees : -degrees) + 360) % 360;
      frame(id, y.getBuffer().slice(), img.getWidth(), img.getHeight(), y.getRowStride(), angle);
    } catch (IllegalStateException e) {
      app.runOnUiThread(() -> close(0));
    }
  }

  // Release the reader on its own handler, after any in-flight native call.
  void close(int reason) {
    if (closed) return;
    closed = true;
    if (app.camera == this) app.camera = null;
    if (session != null) session.close();
    if (device != null) device.close();
    if (frames != null) {
      frames.post(() -> { if (reader != null) reader.close(); });
      worker.quitSafely();
    }
    if (reason <= 0) status(id, reason, 0);
  }
}
