#include "_cgo_export.h"
#include <jni.h>

JNIEXPORT void JNICALL Java_org_fego_FegoCamera_status(JNIEnv *env, jclass cls, jlong id, jint count, jint flash) {
    fe_qr_status(id, count, flash);
}

JNIEXPORT void JNICALL Java_org_fego_FegoCamera_frame(JNIEnv *env, jclass cls, jlong id, jobject data,
                                                      jint w, jint h, jint stride, jint rotation) {
    fe_qr_frame(id, (*env)->GetDirectBufferAddress(env, data), (*env)->GetDirectBufferCapacity(env, data),
                w, h, stride, rotation);
}
