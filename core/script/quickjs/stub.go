//go:build !cgo

// Package quickjs without cgo cannot embed the engine. CI checks run with
// CGO_ENABLED=0 and still compile every package, so this stub mirrors the
// cgo API and reports unavailability instead of linking QuickJS-NG.
package quickjs

import "errors"

// ErrUnavailable marks every entry point of a build without cgo.
var ErrUnavailable = errors.New("quickjs: engine unavailable without cgo")

// Error is a JavaScript exception captured with its stack when available.
type Error struct {
	Message string
	Stack   string
}

func (e *Error) Error() string { return e.Message }

type Runtime struct{}

type Context struct{}

// Value is a placeholder in a no-cgo build.
type Value struct{}

// HostFunc is a Go function callable from JavaScript.
type HostFunc func(ctx *Context, this Value, args []Value) (Value, error)

func NewRuntime() (*Runtime, error)                 { return nil, ErrUnavailable }
func (r *Runtime) SetMemoryLimit(uint64)            {}
func (r *Runtime) SetMaxStackSize(uint64)           {}
func (r *Runtime) SetInterruptHandler(func() bool)  {}
func (r *Runtime) NewContext() (*Context, error)    { return nil, ErrUnavailable }
func (r *Runtime) ExecutePendingJob() (bool, error) { return false, ErrUnavailable }
func (r *Runtime) RunGC()                           {}
func (r *Runtime) Close()                           {}

func (c *Context) Eval(string, string) (Value, error)           { return Value{}, ErrUnavailable }
func (c *Context) GlobalObject() Value                          { return Value{} }
func (c *Context) NewObject() Value                             { return Value{} }
func (c *Context) NewArray() (Value, error)                     { return Value{}, ErrUnavailable }
func (c *Context) NewString(string) (Value, error)              { return Value{}, ErrUnavailable }
func (c *Context) NewInt64(int64) Value                         { return Value{} }
func (c *Context) NewFloat64(float64) Value                     { return Value{} }
func (c *Context) NewBool(bool) Value                           { return Value{} }
func (c *Context) Null() Value                                  { return Value{} }
func (c *Context) Undefined() Value                             { return Value{} }
func (c *Context) NewUint8Array([]byte) Value                   { return Value{} }
func (c *Context) RegisterFunc(string, HostFunc) (Value, error) { return Value{}, ErrUnavailable }
func (c *Context) JSONParse(string) (Value, error)              { return Value{}, ErrUnavailable }
func (c *Context) JSONStringify(Value) (string, error)          { return "", ErrUnavailable }
func (c *Context) Close()                                       {}

func (v Value) Dup() Value              { return v }
func (v Value) Free()                   {}
func (v Value) IsException() bool       { return false }
func (v Value) IsUndefined() bool       { return true }
func (v Value) IsNull() bool            { return false }
func (v Value) IsBool() bool            { return false }
func (v Value) IsNumber() bool          { return false }
func (v Value) IsString() bool          { return false }
func (v Value) IsObject() bool          { return false }
func (v Value) IsArray() bool           { return false }
func (v Value) IsFunction() bool        { return false }
func (v Value) IsNil() bool             { return true }
func (v Value) IsUint8Array() bool      { return false }
func (v Value) IsArrayBuffer() bool     { return false }
func (v Value) String() string          { return "" }
func (v Value) ToBool() bool            { return false }
func (v Value) ToInt64() int64          { return 0 }
func (v Value) ToFloat64() float64      { return 0 }
func (v Value) Bytes() ([]byte, error)  { return nil, ErrUnavailable }
func (v Value) Get(string) Value        { return Value{} }
func (v Value) Set(string, Value)       {}
func (v Value) GetIndex(int) Value      { return Value{} }
func (v Value) SetIndex(int, Value)     {}
func (v Value) Keys() ([]string, error) { return nil, ErrUnavailable }
func (v Value) Length() int             { return 0 }
func (v Value) Call(Value, []Value) (Value, error) {
	return Value{}, ErrUnavailable
}
