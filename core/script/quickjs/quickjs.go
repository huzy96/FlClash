//go:build cgo

// Package quickjs is the narrow cgo wrapper over the vendored QuickJS-NG
// engine. Nothing here knows about scripts, timers or HTTP: it only exposes
// runtimes, contexts, values and host functions. Every value must be freed
// exactly once unless it was borrowed from an engine callback, and one
// runtime may only be touched from a single goroutine (the session owner is
// responsible for locking the OS thread when it needs thread affinity).
package quickjs

/*
#cgo CFLAGS: -D_GNU_SOURCE -std=c11
#include <stdlib.h>
#include "bridge.h"
*/
import "C"

import (
	"errors"
	"sync"
	"sync/atomic"
	"unicode/utf8"
	"unsafe"
)

// Error is a JavaScript exception captured with its stack when available.
type Error struct {
	Message string
	Stack   string
}

func (e *Error) Error() string { return e.Message }

var (
	registryMu sync.Mutex
	registry   = map[uintptr]*runtimeState{}
	nextHandle atomic.Uintptr
)

type runtimeState struct {
	interrupt func() bool
	contexts  map[*C.JSContext]*Context
}

func lookupRuntime(handle uintptr) *runtimeState {
	registryMu.Lock()
	defer registryMu.Unlock()
	return registry[handle]
}

// Runtime is one QuickJS-NG runtime. Not safe for concurrent use.
type Runtime struct {
	rt     *C.JSRuntime
	handle uintptr
	state  *runtimeState
	closed bool
}

func NewRuntime() (*Runtime, error) {
	rt := C.JS_NewRuntime()
	if rt == nil {
		return nil, errors.New("quickjs: JS_NewRuntime failed")
	}
	state := &runtimeState{contexts: map[*C.JSContext]*Context{}}
	handle := nextHandle.Add(1)
	registryMu.Lock()
	registry[handle] = state
	registryMu.Unlock()
	return &Runtime{rt: rt, handle: handle, state: state}, nil
}

func (r *Runtime) SetMemoryLimit(bytes uint64) {
	C.JS_SetMemoryLimit(r.rt, C.size_t(bytes))
}

func (r *Runtime) SetMaxStackSize(bytes uint64) {
	C.JS_SetMaxStackSize(r.rt, C.size_t(bytes))
}

// SetInterruptHandler installs a cheap cancellation probe. It runs on the
// executing thread and must not touch the engine; returning true aborts the
// current JS execution with an interrupt error.
func (r *Runtime) SetInterruptHandler(fn func() bool) {
	r.state.interrupt = fn
	if fn == nil {
		C.qjsBridgeClearInterrupt(r.rt)
		return
	}
	C.qjsBridgeSetInterrupt(r.rt, C.uintptr_t(r.handle))
}

func (r *Runtime) NewContext() (*Context, error) {
	ctx := C.JS_NewContext(r.rt)
	if ctx == nil {
		return nil, errors.New("quickjs: JS_NewContext failed")
	}
	c := &Context{ctx: ctx, rt: r}
	r.state.contexts[ctx] = c
	return c, nil
}

// ExecutePendingJob runs one queued Promise job. ran reports whether a job
// was executed; a job that throws comes back as an *Error.
func (r *Runtime) ExecutePendingJob() (ran bool, err error) {
	var pctx *C.JSContext
	ret := C.JS_ExecutePendingJob(r.rt, &pctx)
	if ret < 0 {
		return false, exceptionFrom(pctx)
	}
	return ret > 0, nil
}

func (r *Runtime) RunGC() { C.JS_RunGC(r.rt) }

// Close frees every remaining context and then the runtime. Values borrowed
// from callbacks must not be used afterwards.
func (r *Runtime) Close() {
	if r.closed {
		return
	}
	r.closed = true
	r.state.interrupt = nil
	for c := range r.state.contexts {
		C.JS_FreeContext(c)
	}
	r.state.contexts = nil
	C.qjsBridgeClearInterrupt(r.rt)
	C.JS_FreeRuntime(r.rt)
	registryMu.Lock()
	delete(registry, r.handle)
	registryMu.Unlock()
	r.rt = nil
}

// HostFunc is a Go function callable from JavaScript. The this and args
// values are borrowed: they must not be freed and must not escape the call.
// Returning an error throws it as a JS exception.
type HostFunc func(ctx *Context, this Value, args []Value) (Value, error)

// Context is one QuickJS-NG context inside a runtime.
type Context struct {
	ctx   *C.JSContext
	rt    *Runtime
	funcs []HostFunc
}

// Eval compiles and runs source as global (sloppy-mode) code.
func (c *Context) Eval(source, filename string) (Value, error) {
	buf := C.CBytes([]byte(source))
	defer C.free(buf)
	name := C.CString(filename)
	defer C.free(unsafe.Pointer(name))
	v := C.JS_Eval(c.ctx, (*C.char)(buf), C.size_t(len(source)), name, C.int(C.JS_EVAL_TYPE_GLOBAL))
	val := Value{ctx: c.ctx, v: v, owned: true}
	if val.IsException() {
		return Value{}, c.pendingException()
	}
	return val, nil
}

func (c *Context) GlobalObject() Value {
	return Value{ctx: c.ctx, v: C.JS_GetGlobalObject(c.ctx), owned: true}
}

func (c *Context) NewObject() Value {
	return Value{ctx: c.ctx, v: C.JS_NewObject(c.ctx), owned: true}
}

func (c *Context) NewArray() (Value, error) {
	v := C.JS_NewArray(c.ctx)
	val := Value{ctx: c.ctx, v: v, owned: true}
	if val.IsException() {
		return Value{}, c.pendingException()
	}
	return val, nil
}

func (c *Context) NewString(s string) (Value, error) {
	if !utf8.ValidString(s) {
		return Value{}, errors.New("quickjs: invalid UTF-8 string")
	}
	buf := C.CBytes([]byte(s))
	defer C.free(buf)
	return Value{ctx: c.ctx, v: C.JS_NewStringLen(c.ctx, (*C.char)(buf), C.size_t(len(s))), owned: true}, nil
}

func (c *Context) NewInt64(n int64) Value {
	return Value{ctx: c.ctx, v: C.JS_NewInt64(c.ctx, C.int64_t(n)), owned: true}
}

func (c *Context) NewFloat64(f float64) Value {
	return Value{ctx: c.ctx, v: C.JS_NewFloat64(c.ctx, C.double(f)), owned: true}
}

func (c *Context) NewBool(b bool) Value {
	return Value{ctx: c.ctx, v: C.JS_NewBool(c.ctx, C.bool(b)), owned: true}
}

func (c *Context) Null() Value {
	return Value{ctx: c.ctx, v: C.qjsBridgeNull(), owned: true}
}

func (c *Context) Undefined() Value {
	return Value{ctx: c.ctx, v: C.qjsBridgeUndefined(), owned: true}
}

// NewUint8Array copies data into a JS Uint8Array.
func (c *Context) NewUint8Array(data []byte) Value {
	var ptr *C.uint8_t
	if len(data) > 0 {
		ptr = (*C.uint8_t)(unsafe.Pointer(&data[0]))
	}
	return Value{ctx: c.ctx, v: C.JS_NewUint8ArrayCopy(c.ctx, ptr, C.size_t(len(data))), owned: true}
}

// RegisterFunc creates a JS function backed by fn. The caller installs the
// returned value wherever the script should see it.
func (c *Context) RegisterFunc(name string, fn HostFunc) (Value, error) {
	c.funcs = append(c.funcs, fn)
	magic := len(c.funcs) - 1
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	v := C.qjsBridgeNewClosure(c.ctx, cname, 0, C.int(magic), C.uintptr_t(c.rt.handle))
	val := Value{ctx: c.ctx, v: v, owned: true}
	if val.IsException() {
		return Value{}, c.pendingException()
	}
	return val, nil
}

// JSONParse decodes text into a JS value, the JSON.parse equivalent.
func (c *Context) JSONParse(text string) (Value, error) {
	buf := C.CBytes([]byte(text))
	defer C.free(buf)
	name := C.CString("<json>")
	defer C.free(unsafe.Pointer(name))
	v := C.JS_ParseJSON(c.ctx, (*C.char)(buf), C.size_t(len(text)), name)
	val := Value{ctx: c.ctx, v: v, owned: true}
	if val.IsException() {
		return Value{}, c.pendingException()
	}
	return val, nil
}

// JSONStringify serialises a value, the JSON.stringify equivalent.
func (c *Context) JSONStringify(v Value) (string, error) {
	out := C.JS_JSONStringify(c.ctx, v.v, c.Undefined().v, c.Undefined().v)
	val := Value{ctx: c.ctx, v: out, owned: true}
	if val.IsException() {
		return "", c.pendingException()
	}
	defer val.Free()
	if val.IsUndefined() {
		return "", errors.New("quickjs: value is not JSON serialisable")
	}
	return val.String(), nil
}

func (c *Context) pendingException() error {
	return exceptionFrom(c.ctx)
}

// Throw raises message as a JS exception inside the current host call.
func (c *Context) throw(message string) Value {
	msg, err := c.NewString(message)
	if err != nil {
		return Value{ctx: c.ctx, v: C.qjsBridgeException(), owned: true}
	}
	return Value{ctx: c.ctx, v: C.JS_Throw(c.ctx, msg.v), owned: true}
}

// Close frees the context. The runtime frees any context still open.
func (c *Context) Close() {
	if c.ctx == nil {
		return
	}
	delete(c.rt.state.contexts, c.ctx)
	C.JS_FreeContext(c.ctx)
	c.ctx = nil
}

func exceptionFrom(ctx *C.JSContext) error {
	if ctx == nil {
		return errors.New("quickjs: pending job failed without a context")
	}
	exc := C.JS_GetException(ctx)
	v := Value{ctx: ctx, v: exc, owned: true}
	defer v.Free()
	errOut := &Error{Message: "quickjs exception"}
	if msg := C.qjsBridgeExceptionMessage(ctx, exc); msg != nil {
		errOut.Message = C.GoString(msg)
		C.free(unsafe.Pointer(msg))
	}
	if stack := C.qjsBridgeExceptionStack(ctx, exc); stack != nil {
		errOut.Stack = C.GoString(stack)
		C.free(unsafe.Pointer(stack))
	}
	return errOut
}

// Value is one JavaScript value. Values created by this wrapper are owned and
// must be freed; values handed to a HostFunc are borrowed and must not be
// freed or retained past the call.
type Value struct {
	ctx   *C.JSContext
	v     C.JSValue
	owned bool
}

// Dup returns an owned extra reference to the value, letting a HostFunc keep
// a callback or Promise beyond its own call.
func (v Value) Dup() Value {
	return Value{ctx: v.ctx, v: C.JS_DupValue(v.ctx, v.v), owned: true}
}

func (v Value) Free() {
	if v.owned && v.ctx != nil {
		C.JS_FreeValue(v.ctx, v.v)
		v.owned = false
	}
}

func (v Value) IsException() bool { return bool(C.JS_IsException(v.v)) }
func (v Value) IsUndefined() bool { return bool(C.JS_IsUndefined(v.v)) }
func (v Value) IsNull() bool      { return bool(C.JS_IsNull(v.v)) }
func (v Value) IsBool() bool      { return bool(C.JS_IsBool(v.v)) }
func (v Value) IsNumber() bool    { return bool(C.JS_IsNumber(v.v)) }
func (v Value) IsString() bool    { return bool(C.JS_IsString(v.v)) }
func (v Value) IsObject() bool    { return bool(C.JS_IsObject(v.v)) }
func (v Value) IsArray() bool     { return bool(C.JS_IsArray(v.v)) }
func (v Value) IsFunction() bool  { return bool(C.JS_IsFunction(v.ctx, v.v)) }
func (v Value) IsNil() bool       { return v.ctx == nil }

// IsUint8Array reports whether the value is specifically a Uint8Array view.
func (v Value) IsUint8Array() bool {
	return C.JS_GetTypedArrayType(v.v) == C.JS_TYPED_ARRAY_UINT8
}

func (v Value) IsArrayBuffer() bool { return bool(C.JS_IsArrayBuffer(v.v)) }

func clearPending(ctx *C.JSContext) {
	exc := C.JS_GetException(ctx)
	C.JS_FreeValue(ctx, exc)
}

// String converts the value with ToString semantics.
func (v Value) String() string {
	var length C.size_t
	s := C.JS_ToCStringLen(v.ctx, &length, v.v)
	if s == nil {
		return ""
	}
	out := C.GoStringN(s, C.int(length))
	C.JS_FreeCString(v.ctx, s)
	return out
}

func (v Value) ToBool() bool { return C.JS_ToBool(v.ctx, v.v) != 0 }

func (v Value) ToInt64() int64 {
	var out C.int64_t
	if C.JS_ToInt64(v.ctx, &out, v.v) != 0 {
		return 0
	}
	return int64(out)
}

func (v Value) ToFloat64() float64 {
	var out C.double
	if C.JS_ToFloat64(v.ctx, &out, v.v) != 0 {
		return 0
	}
	return float64(out)
}

// Bytes copies the contents of a Uint8Array or ArrayBuffer.
func (v Value) Bytes() ([]byte, error) {
	if v.IsUint8Array() {
		var offset, length, perElement C.size_t
		buf := C.JS_GetTypedArrayBuffer(v.ctx, v.v, &offset, &length, &perElement)
		buffer := Value{ctx: v.ctx, v: buf, owned: true}
		defer buffer.Free()
		if buffer.IsException() {
			return nil, errors.New("quickjs: not an array buffer view")
		}
		var size C.size_t
		ptr := C.JS_GetArrayBuffer(v.ctx, &size, buffer.v)
		if ptr == nil || offset+length > size {
			return nil, errors.New("quickjs: detached array buffer")
		}
		out := make([]byte, int(length))
		if length > 0 {
			copy(out, unsafe.Slice((*byte)(unsafe.Add(unsafe.Pointer(ptr), offset)), int(length)))
		}
		return out, nil
	}
	var size C.size_t
	ptr := C.JS_GetArrayBuffer(v.ctx, &size, v.v)
	if ptr == nil {
		clearPending(v.ctx)
		return nil, errors.New("quickjs: not a Uint8Array or ArrayBuffer")
	}
	return C.GoBytes(unsafe.Pointer(ptr), C.int(size)), nil
}

// Get reads an own or inherited property; the returned value is owned.
func (v Value) Get(name string) Value {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	return Value{ctx: v.ctx, v: C.JS_GetPropertyStr(v.ctx, v.v, cname), owned: true}
}

// Set writes a property, keeping the caller's reference to val intact.
func (v Value) Set(name string, val Value) {
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	C.JS_SetPropertyStr(v.ctx, v.v, cname, C.JS_DupValue(v.ctx, val.v))
}

// GetIndex reads an array element; the returned value is owned.
func (v Value) GetIndex(i int) Value {
	return Value{ctx: v.ctx, v: C.JS_GetPropertyUint32(v.ctx, v.v, C.uint32_t(i)), owned: true}
}

// SetIndex writes an array element, keeping the caller's reference.
func (v Value) SetIndex(i int, val Value) {
	C.JS_SetPropertyUint32(v.ctx, v.v, C.uint32_t(i), C.JS_DupValue(v.ctx, val.v))
}

// Keys lists the object's own enumerable string keys.
func (v Value) Keys() ([]string, error) {
	var tab *C.JSPropertyEnum
	var length C.uint32_t
	flags := C.int(C.JS_GPN_STRING_MASK | C.JS_GPN_ENUM_ONLY)
	if C.JS_GetOwnPropertyNames(v.ctx, &tab, &length, v.v, flags) != 0 {
		return nil, errors.New("quickjs: cannot list properties")
	}
	defer C.js_free(v.ctx, unsafe.Pointer(tab))
	keys := make([]string, 0, int(length))
	for i := 0; i < int(length); i++ {
		entry := *(*C.JSPropertyEnum)(unsafe.Add(unsafe.Pointer(tab), i*int(unsafe.Sizeof(C.JSPropertyEnum{}))))
		name := C.JS_AtomToCString(v.ctx, entry.atom)
		keys = append(keys, C.GoString(name))
		C.JS_FreeCString(v.ctx, name)
		C.JS_FreeAtom(v.ctx, entry.atom)
	}
	return keys, nil
}

// Length reads the array-like length property.
func (v Value) Length() int {
	length := v.Get("length")
	defer length.Free()
	return int(length.ToInt64())
}

// Call invokes the value as a function with thisVal as the receiver.
func (v Value) Call(thisVal Value, args []Value) (Value, error) {
	var argv *C.JSValue
	if len(args) > 0 {
		buf := make([]C.JSValue, len(args))
		for i, arg := range args {
			buf[i] = arg.v
		}
		argv = &buf[0]
	}
	out := C.JS_Call(v.ctx, v.v, thisVal.v, C.int(len(args)), argv)
	val := Value{ctx: v.ctx, v: out, owned: true}
	if val.IsException() {
		return Value{}, exceptionFrom(v.ctx)
	}
	return val, nil
}

// dispatchClosure routes a C closure call to the registered Go function.
// Everything here runs on the engine's executing thread.
func dispatchClosure(ctx *C.JSContext, thisVal *C.JSValue, argc int, argv *C.JSValue, handle uintptr, magic int) (result C.JSValue) {
	state := lookupRuntime(handle)
	if state == nil {
		return throwPlain(ctx, "quickjs: host call after runtime close")
	}
	c := state.contexts[ctx]
	if c == nil || magic < 0 || magic >= len(c.funcs) {
		return throwPlain(ctx, "quickjs: unknown host function")
	}
	var args []Value
	if argc > 0 {
		borrowed := unsafe.Slice(argv, argc)
		args = make([]Value, argc)
		for i := range borrowed {
			args[i] = Value{ctx: ctx, v: borrowed[i]}
		}
	}
	this := Value{ctx: ctx, v: *thisVal}
	out, err := c.funcs[magic](c, this, args)
	if err != nil {
		thrown := c.throw(err.Error())
		return thrown.v
	}
	if !out.owned {
		// A host function returning a borrowed value would dangle once the
		// engine consumes it; duplicate instead of trusting the caller.
		dup := out.Dup()
		return dup.v
	}
	return out.v
}

func throwPlain(ctx *C.JSContext, message string) C.JSValue {
	msg := C.CString(message)
	defer C.free(unsafe.Pointer(msg))
	s := C.JS_NewString(ctx, msg)
	return C.JS_Throw(ctx, s)
}
