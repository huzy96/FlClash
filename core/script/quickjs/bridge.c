#include "bridge.h"

#include <stdlib.h>
#include <string.h>

int qjsBridgeInterrupt(JSContext *ctx, void *opaque) {
    (void)ctx;
    return goQJSInterrupt((uintptr_t)opaque);
}

JSValue qjsBridgeClosure(JSContext *ctx, JSValueConst this_val, int argc,
                         JSValueConst *argv, int magic, void *opaque) {
    JSValue out;
    // argv arrives as const; the Go side only reads it and never frees the
    // borrowed values, so the cast drops no real guarantee.
    goQJSClosure(ctx, (JSValue *)&this_val, argc, (JSValue *)argv,
                 (uintptr_t)opaque, magic, &out);
    return out;
}

void qjsBridgeSetInterrupt(JSRuntime *rt, uintptr_t handle) {
    JS_SetInterruptHandler(rt, qjsBridgeInterrupt, (void *)handle);
}

void qjsBridgeClearInterrupt(JSRuntime *rt) {
    JS_SetInterruptHandler(rt, NULL, NULL);
}

JSValue qjsBridgeNewClosure(JSContext *ctx, const char *name, int length,
                            int magic, uintptr_t handle) {
    return JS_NewCClosure(ctx, qjsBridgeClosure, name, NULL, length, magic,
                          (void *)handle);
}

JSValue qjsBridgeUndefined(void) { return JS_UNDEFINED; }
JSValue qjsBridgeNull(void) { return JS_NULL; }
JSValue qjsBridgeException(void) { return JS_EXCEPTION; }

static char *qjsBridgeCString(JSContext *ctx, JSValueConst v) {
    size_t len = 0;
    const char *s = JS_ToCStringLen(ctx, &len, v);
    if (s == NULL) {
        return NULL;
    }
    char *copy = (char *)malloc(len + 1);
    if (copy != NULL) {
        memcpy(copy, s, len);
        copy[len] = '\0';
    }
    JS_FreeCString(ctx, s);
    return copy;
}

char *qjsBridgeExceptionMessage(JSContext *ctx, JSValue exc) {
    JSValue msg = JS_GetPropertyStr(ctx, exc, "message");
    char *out = NULL;
    if (!JS_IsUndefined(msg) && !JS_IsException(msg)) {
        out = qjsBridgeCString(ctx, msg);
    }
    JS_FreeValue(ctx, msg);
    if (out == NULL) {
        out = qjsBridgeCString(ctx, exc);
    }
    return out;
}

char *qjsBridgeExceptionStack(JSContext *ctx, JSValue exc) {
    JSValue stack = JS_GetPropertyStr(ctx, exc, "stack");
    char *out = NULL;
    if (!JS_IsUndefined(stack) && !JS_IsException(stack)) {
        out = qjsBridgeCString(ctx, stack);
    }
    JS_FreeValue(ctx, stack);
    return out;
}
