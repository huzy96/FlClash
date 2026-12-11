// Bridge between the narrow Go wrapper and the vendored QuickJS-NG engine.
// QuickJS constants are macros that cgo cannot read and the closure/interrupt
// registrations take C function pointers, so every engine touch from Go goes
// through one of these declarations.
#ifndef FLCLASH_QJS_BRIDGE_H
#define FLCLASH_QJS_BRIDGE_H

#include <stdint.h>
#include "quickjs.h"

// Implemented by export.go through cgo.
int goQJSInterrupt(uintptr_t handle);
void goQJSClosure(JSContext *ctx, JSValue *this_val, int argc, JSValue *argv,
                  uintptr_t handle, int magic, JSValue *out);

int qjsBridgeInterrupt(JSContext *ctx, void *opaque);
JSValue qjsBridgeClosure(JSContext *ctx, JSValueConst this_val, int argc,
                         JSValueConst *argv, int magic, void *opaque);

void qjsBridgeSetInterrupt(JSRuntime *rt, uintptr_t handle);
void qjsBridgeClearInterrupt(JSRuntime *rt);
JSValue qjsBridgeNewClosure(JSContext *ctx, const char *name, int length,
                            int magic, uintptr_t handle);

JSValue qjsBridgeUndefined(void);
JSValue qjsBridgeNull(void);
JSValue qjsBridgeException(void);

// Exception text and stack for a thrown value. Both return malloc'ed strings
// the caller frees; either may be NULL.
char *qjsBridgeExceptionMessage(JSContext *ctx, JSValue exc);
char *qjsBridgeExceptionStack(JSContext *ctx, JSValue exc);

#endif
