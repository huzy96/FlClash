//go:build cgo

package quickjs

/*
#include "bridge.h"
*/
import "C"

// The engine calls back into Go only through these two entry points, both
// from the thread that is executing JavaScript. They never run concurrently
// with each other for one runtime because the session serialises engine use.

//export goQJSInterrupt
func goQJSInterrupt(handle C.uintptr_t) C.int {
	state := lookupRuntime(uintptr(handle))
	if state == nil || state.interrupt == nil {
		return 0
	}
	if state.interrupt() {
		return 1
	}
	return 0
}

//export goQJSClosure
func goQJSClosure(ctx *C.JSContext, thisVal *C.JSValue, argc C.int, argv *C.JSValue, handle C.uintptr_t, magic C.int, out *C.JSValue) {
	*out = dispatchClosure(ctx, thisVal, int(argc), argv, uintptr(handle), int(magic))
}
