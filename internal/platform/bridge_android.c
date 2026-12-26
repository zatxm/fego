// go:build android

#include "_cgo_export.h"
#include <android/bitmap.h>
#include <jni.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>

// The Activity class owns only a weak reference to the currently attached view.
static JavaVM *vm;
static jclass host;
static jmethodID wake, tile, current, layer_tile, layer_state, scroll;
static _Thread_local JNIEnv *frame_env;
static _Thread_local jobject frame_view;
extern void FegoStart(void);

JNIEXPORT jint JNICALL JNI_OnLoad(JavaVM *jvm, void *unused) {
    JNIEnv *env = NULL;
    if ((*jvm)->GetEnv(jvm, (void **)&env, JNI_VERSION_1_6) != JNI_OK)
        return JNI_ERR;
    jclass cls = (*env)->FindClass(env, "org/fego/FegoActivity$Surface");
    if (!cls)
        return JNI_ERR;
    host = (*env)->NewGlobalRef(env, cls);
    wake = (*env)->GetStaticMethodID(env, cls, "wake", "()V");
    tile = (*env)->GetMethodID(env, cls, "tile", "(IIIIIII)Landroid/graphics/Bitmap;");
    current = (*env)->GetStaticMethodID(env, cls, "currentView", "()Lorg/fego/FegoActivity$Surface;");
    layer_tile = (*env)->GetMethodID(env, cls, "layerTile", "(IIIIIII)Landroid/graphics/Bitmap;");
    layer_state = (*env)->GetMethodID(env, cls, "layerState", "()[I");
    scroll = (*env)->GetMethodID(env, cls, "scroll", "(IIIII)Z");
    if (!host || !wake || !tile || !current || !layer_tile || !layer_state || !scroll)
        return JNI_ERR;
    vm = jvm;
    return JNI_VERSION_1_6;
}

void fe_wake(void) {
    if (!vm)
        return;
    JNIEnv *env = NULL;
    int attach = (*vm)->GetEnv(vm, (void **)&env, JNI_VERSION_1_6) == JNI_EDETACHED;
    if (attach && (*vm)->AttachCurrentThread(vm, &env, NULL) != JNI_OK)
        return;
    (*env)->CallStaticVoidMethod(env, host, wake);
    if (attach)
        (*vm)->DetachCurrentThread(vm);
}

// Shared with FegoActivity.Surface.TILE and the Android paint band height.
#define TILE 64
// A uniform opaque region needs no Java bitmap storage.
static uint32_t solid_color(const uint8_t *pixels, int w, int h, int stride) {
    if (pixels[3] != 255)
        return 0;
    uint32_t color;
    memcpy(&color, pixels, sizeof(color));
    for (int row = 0; row < h; row++) {
        const uint8_t *line = pixels + row * stride;
        for (int col = 0; col < w; col++) {
            uint32_t pixel;
            memcpy(&pixel, line + col * 4, sizeof(pixel));
            if (pixel != color)
                return 0;
        }
    }
    return 0xff000000u | ((uint32_t)pixels[0] << 16) |
           ((uint32_t)pixels[1] << 8) | pixels[2];
}

static int floor_div(int a, int b) { return a >= 0 ? a / b : -((-a + b - 1) / b); }

// Copies a window rectangle into the tiles returned by method, whose grid is
// shifted up by offset: the scroll layer's tiles are in layer coordinates.
static void upload_grid(JNIEnv *env, jobject view, jmethodID method, int offset, int x, int y, int width,
                        int height, int stride, const uint8_t *pixels) {
    for (int top = y; top < y + height;) {
        int ly = top - offset, ty = floor_div(ly, TILE), dy = ly - ty * TILE, h = TILE - dy;
        if (h > y + height - top)
            h = y + height - top;
        for (int left = x; left < x + width;) {
            int tx = left / TILE, dx = left % TILE, w = TILE - dx;
            if (w > x + width - left)
                w = x + width - left;
            const uint8_t *src = pixels + (top - y) * stride + (left - x) * 4;
            uint32_t color = solid_color(src, w, h, stride);
            jobject bitmap = (*env)->CallObjectMethod(env, view, method, tx, ty, dx, dy, w, h, (jint)color);
            AndroidBitmapInfo info;
            void *dst;
            if (bitmap && AndroidBitmap_getInfo(env, bitmap, &info) == 0 && dx + w <= (int)info.width &&
                dy + h <= (int)info.height && AndroidBitmap_lockPixels(env, bitmap, &dst) == 0) {
                for (int row = 0; row < h; row++)
                    memcpy((char *)dst + (dy + row) * info.stride + dx * 4, src + row * stride, w * 4);
                AndroidBitmap_unlockPixels(env, bitmap);
            }
            if (bitmap)
                (*env)->DeleteLocalRef(env, bitmap);
            left += w;
        }
        top += h;
    }
}

void fe_upload(int x, int y, int width, int height, int stride, const void *pixels) {
    JNIEnv *env = frame_env;
    jobject view = frame_view;
    if (!env) {
        // A custom view can present directly from an input callback.
        if (!vm || (*vm)->GetEnv(vm, (void **)&env, JNI_VERSION_1_6) != JNI_OK)
            return;
        view = (*env)->CallStaticObjectMethod(env, host, current);
        if (!view)
            return;
    }
    const uint8_t *p = pixels;
    jint l[6] = {0};
    jintArray state = (*env)->CallObjectMethod(env, view, layer_state);
    if (state) {
        (*env)->GetIntArrayRegion(env, state, 0, 6, l);
        (*env)->DeleteLocalRef(env, state);
    }
    // Pixels inside the scroll layer go to its tiles; the rest to the screen.
    int ix0 = x > l[1] ? x : l[1], iy0 = y > l[2] ? y : l[2];
    int ix1 = x + width < l[1] + l[3] ? x + width : l[1] + l[3];
    int iy1 = y + height < l[2] + l[4] ? y + height : l[2] + l[4];
    if (!l[0] || ix0 >= ix1 || iy0 >= iy1) {
        upload_grid(env, view, tile, 0, x, y, width, height, stride, p);
    } else {
        upload_grid(env, view, layer_tile, l[5], ix0, iy0, ix1 - ix0, iy1 - iy0, stride,
                    p + (iy0 - y) * stride + (ix0 - x) * 4);
        if (iy0 > y)
            upload_grid(env, view, tile, 0, x, y, width, iy0 - y, stride, p);
        if (iy1 < y + height)
            upload_grid(env, view, tile, 0, x, iy1, width, y + height - iy1, stride, p + (iy1 - y) * stride);
        if (ix0 > x)
            upload_grid(env, view, tile, 0, x, iy0, ix0 - x, iy1 - iy0, stride, p + (iy0 - y) * stride);
        if (ix1 < x + width)
            upload_grid(env, view, tile, 0, ix1, iy0, x + width - ix1, iy1 - iy0, stride,
                        p + (iy0 - y) * stride + (ix1 - x) * 4);
    }
    if (!frame_view) {
        (*env)->DeleteLocalRef(env, view);
        fe_wake();
    }
}

// fe_scroll moves a window rectangle's pixels by dy during a frame. The view
// translates its scroll layer instead of rewriting tile pixels, so the GPU
// keeps the textures it already has.
int fe_scroll(int x, int y, int width, int height, int dy) {
    JNIEnv *env = frame_env;
    if (!env || !frame_view)
        return 0;
    return (*env)->CallBooleanMethod(env, frame_view, scroll, x, y, width, height, dy) ? 1 : 0;
}

JNIEXPORT void JNICALL Java_org_fego_FegoActivity_start(JNIEnv *env, jclass cls) { FegoStart(); }

JNIEXPORT jbyteArray JNICALL Java_org_fego_FegoActivity_frame(JNIEnv *env, jclass cls, jobject view, jint w,
                                                              jint h, jfloat scale, jboolean reset,
                                                              jint accessible) {
    frame_env = env;
    frame_view = view;
    char *state = fe_frame(w, h, scale, reset, accessible);
    frame_view = NULL;
    frame_env = NULL;
    if (!state)
        return NULL;
    int n = (int)strlen(state);
    jbyteArray data = (*env)->NewByteArray(env, n);
    if (data)
        (*env)->SetByteArrayRegion(env, data, 0, n, (jbyte *)state);
    free(state);
    return data;
}
JNIEXPORT void JNICALL Java_org_fego_FegoActivity_pointer(JNIEnv *env, jclass cls, jint kind, jfloat x,
                                                          jfloat y, jfloat dx, jfloat dy, jint flags) {
    fe_pointer(kind, x, y, dx, dy, flags);
}

JNIEXPORT void JNICALL Java_org_fego_FegoActivity_touch(JNIEnv *env, jclass cls, jint kind, jfloat x,
                                                        jfloat y) {
    fe_touch(kind, x, y);
}
JNIEXPORT void JNICALL Java_org_fego_FegoActivity_edit(JNIEnv *env, jclass cls, jbyteArray data, jint start,
                                                       jint end) {
    int n = (*env)->GetArrayLength(env, data);
    if (n > 4 * 1024 * 1024)
        return;
    jbyte *p = (*env)->GetByteArrayElements(env, data, NULL);
    if (p) {
        fe_edit((char *)p, n, start, end);
        (*env)->ReleaseByteArrayElements(env, data, p, JNI_ABORT);
    }
}
JNIEXPORT void JNICALL Java_org_fego_FegoActivity_event(JNIEnv *env, jclass cls, jint kind, jbyteArray data,
                                                        jint flags, jlong id) {
    int n = data ? (*env)->GetArrayLength(env, data) : 0;
    if (n > 4 * 1024 * 1024)
        return;
    jbyte *p = n ? (*env)->GetByteArrayElements(env, data, NULL) : NULL;
    fe_event(kind, (char *)p, n, flags, id);
    if (p)
        (*env)->ReleaseByteArrayElements(env, data, p, JNI_ABORT);
}

// Reuse the Activity class loaded by JNI_OnLoad; FindClass on a Go worker
// thread would use the system class loader instead of the application's.
int fe_camera_control(long long id, int action) {
    if (!vm) return 0;
    JNIEnv *env = NULL;
    int attach = (*vm)->GetEnv(vm, (void **)&env, JNI_VERSION_1_6) == JNI_EDETACHED;
    if (attach && (*vm)->AttachCurrentThread(vm, &env, NULL) != JNI_OK) return 0;
    jmethodID control = (*env)->GetStaticMethodID(env, host, "camera", "(JI)Z");
    int ok = control && (*env)->CallStaticBooleanMethod(env, host, control, (jlong)id, action);
    if ((*env)->ExceptionCheck(env)) {
        (*env)->ExceptionClear(env);
        ok = 0;
    }
    if (attach) (*vm)->DetachCurrentThread(vm);
    return ok;
}
