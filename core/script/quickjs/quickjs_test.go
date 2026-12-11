//go:build cgo

package quickjs

import (
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestContext(t *testing.T) (*Runtime, *Context) {
	t.Helper()
	rt, err := NewRuntime()
	if err != nil {
		t.Fatalf("NewRuntime: %v", err)
	}
	ctx, err := rt.NewContext()
	if err != nil {
		rt.Close()
		t.Fatalf("NewContext: %v", err)
	}
	t.Cleanup(rt.Close)
	return rt, ctx
}

func TestEvalBasic(t *testing.T) {
	_, ctx := newTestContext(t)
	v, err := ctx.Eval(`1 + 2`, "test.js")
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	defer v.Free()
	if !v.IsNumber() || v.ToInt64() != 3 {
		t.Fatalf("expected 3, got %v", v.String())
	}
}

func TestEvalModernSyntax(t *testing.T) {
	_, ctx := newTestContext(t)
	v, err := ctx.Eval(`
		const obj = { a: 1, b: [2, 3] };
		const { a, ...rest } = obj;
		const out = a ?? 0;
		[...obj.b, out]?.map(x => x * 2).join(',');
	`, "modern.js")
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	defer v.Free()
	if v.String() != "4,6,2" {
		t.Fatalf("unexpected result %q", v.String())
	}
}

func TestEvalException(t *testing.T) {
	_, ctx := newTestContext(t)
	_, err := ctx.Eval(`throw new TypeError('boom')`, "throw.js")
	if err == nil {
		t.Fatal("expected an exception")
	}
	var jsErr *Error
	if !errors.As(err, &jsErr) {
		t.Fatalf("expected *Error, got %T", err)
	}
	if !strings.Contains(jsErr.Message, "boom") {
		t.Fatalf("message lost: %q", jsErr.Message)
	}
	if !strings.Contains(jsErr.Stack, "throw.js") {
		t.Fatalf("stack lost: %q", jsErr.Stack)
	}
}

func TestHostFunction(t *testing.T) {
	_, ctx := newTestContext(t)
	fn, err := ctx.RegisterFunc("addAll", func(_ *Context, _ Value, args []Value) (Value, error) {
		var sum int64
		for _, arg := range args {
			if !arg.IsNumber() {
				return Value{}, errors.New("not a number")
			}
			sum += arg.ToInt64()
		}
		return ctx.NewInt64(sum), nil
	})
	if err != nil {
		t.Fatalf("RegisterFunc: %v", err)
	}
	global := ctx.GlobalObject()
	defer global.Free()
	global.Set("addAll", fn)
	fn.Free()

	v, err := ctx.Eval(`addAll(1, 2, 3)`, "host.js")
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	defer v.Free()
	if v.ToInt64() != 6 {
		t.Fatalf("expected 6, got %d", v.ToInt64())
	}

	if _, err := ctx.Eval(`addAll('x')`, "host-err.js"); err == nil {
		t.Fatal("expected host error to surface as exception")
	} else if !strings.Contains(err.Error(), "not a number") {
		t.Fatalf("host error text lost: %v", err)
	}
}

func TestPendingJobs(t *testing.T) {
	rt, ctx := newTestContext(t)
	v, err := ctx.Eval(`
		globalThis.log = [];
		Promise.resolve(1).then(x => { log.push(x); return x + 1; }).then(x => log.push(x));
		'queued';
	`, "jobs.js")
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	v.Free()

	for i := 0; i < 16; i++ {
		ran, err := rt.ExecutePendingJob()
		if err != nil {
			t.Fatalf("ExecutePendingJob: %v", err)
		}
		if !ran {
			break
		}
	}
	check, err := ctx.Eval(`log.join(',')`, "check.js")
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	defer check.Free()
	if check.String() != "1,2" {
		t.Fatalf("promise jobs did not run: %q", check.String())
	}
}

func TestInterruptStopsInfiniteLoop(t *testing.T) {
	rt, ctx := newTestContext(t)
	var stop atomic.Bool
	rt.SetInterruptHandler(func() bool { return stop.Load() })
	done := make(chan error, 1)
	go func() {
		time.Sleep(100 * time.Millisecond)
		stop.Store(true)
	}()
	go func() {
		_, err := ctx.Eval(`while (true) {}`, "loop.js")
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("infinite loop finished without an interrupt error")
		}
	case <-time.After(10 * time.Second):
		t.Fatal("interrupt did not stop the loop")
	}
}

func TestMemoryLimit(t *testing.T) {
	rt, ctx := newTestContext(t)
	rt.SetMemoryLimit(8 << 20)
	_, err := ctx.Eval(`
		const chunks = [];
		while (true) { chunks.push(new ArrayBuffer(1024 * 1024)); }
	`, "memory.js")
	if err == nil {
		t.Fatal("expected out-of-memory failure")
	}
}

func TestStackLimit(t *testing.T) {
	rt, ctx := newTestContext(t)
	rt.SetMaxStackSize(256 << 10)
	_, err := ctx.Eval(`function f() { return f() + 1; } f();`, "stack.js")
	if err == nil {
		t.Fatal("expected stack overflow failure")
	}
	if !strings.Contains(err.Error(), "stack") {
		t.Fatalf("unexpected error: %v", err)
	}
}

func TestUint8ArrayRoundTrip(t *testing.T) {
	_, ctx := newTestContext(t)
	in := []byte{0, 1, 2, 250, 251, 252}
	arr := ctx.NewUint8Array(in)
	global := ctx.GlobalObject()
	defer global.Free()
	global.Set("buf", arr)
	arr.Free()

	v, err := ctx.Eval(`buf.reduce((a, b) => a + b, 0)`, "sum.js")
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	if v.ToInt64() != 756 {
		t.Fatalf("expected 756, got %d", v.ToInt64())
	}
	v.Free()

	back, err := ctx.Eval(`buf`, "read.js")
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	defer back.Free()
	if !back.IsUint8Array() {
		t.Fatal("not a Uint8Array")
	}
	out, err := back.Bytes()
	if err != nil {
		t.Fatalf("Bytes: %v", err)
	}
	if len(out) != len(in) {
		t.Fatalf("length mismatch: %d", len(out))
	}
	for i := range in {
		if out[i] != in[i] {
			t.Fatalf("byte %d mismatch: %d != %d", i, out[i], in[i])
		}
	}
}

func TestInvalidUTF8Rejected(t *testing.T) {
	_, ctx := newTestContext(t)
	if _, err := ctx.NewString(string([]byte{0xff, 0xfe})); err == nil {
		t.Fatal("expected invalid UTF-8 rejection")
	}
}

func TestJSONRoundTrip(t *testing.T) {
	_, ctx := newTestContext(t)
	v, err := ctx.JSONParse(`{"a": 1, "b": ["x", true]}`)
	if err != nil {
		t.Fatalf("JSONParse: %v", err)
	}
	defer v.Free()
	text, err := ctx.JSONStringify(v)
	if err != nil {
		t.Fatalf("JSONStringify: %v", err)
	}
	if text != `{"a":1,"b":["x",true]}` {
		t.Fatalf("round trip mismatch: %q", text)
	}
}

func TestKeysAndProperties(t *testing.T) {
	_, ctx := newTestContext(t)
	obj, err := ctx.JSONParse(`{"alpha": 1, "beta": "two"}`)
	if err != nil {
		t.Fatalf("JSONParse: %v", err)
	}
	defer obj.Free()
	keys, err := obj.Keys()
	if err != nil {
		t.Fatalf("Keys: %v", err)
	}
	if len(keys) != 2 || keys[0] != "alpha" || keys[1] != "beta" {
		t.Fatalf("unexpected keys: %v", keys)
	}
	alpha := obj.Get("alpha")
	defer alpha.Free()
	if alpha.ToInt64() != 1 {
		t.Fatalf("alpha != 1")
	}
	obj.Set("gamma", ctx.NewInt64(3))
	gamma := obj.Get("gamma")
	defer gamma.Free()
	if gamma.ToInt64() != 3 {
		t.Fatalf("gamma != 3")
	}
}

// TestRuntimeChurn exercises repeated create/eval/destroy cycles; run with
// -race and a long -count for the leak and use-after-free smoke test.
func TestRuntimeChurn(t *testing.T) {
	for i := 0; i < 50; i++ {
		rt, err := NewRuntime()
		if err != nil {
			t.Fatalf("NewRuntime: %v", err)
		}
		ctx, err := rt.NewContext()
		if err != nil {
			rt.Close()
			t.Fatalf("NewContext: %v", err)
		}
		v, err := ctx.Eval(`new Array(1000).fill('x').join('')`, "churn.js")
		if err != nil {
			rt.Close()
			t.Fatalf("Eval: %v", err)
		}
		if v.String() != strings.Repeat("x", 1000) {
			t.Fatalf("iteration %d: wrong result", i)
		}
		v.Free()
		ctx.Close()
		rt.Close()
	}
}

func TestBorrowedArgsSurvive(t *testing.T) {
	_, ctx := newTestContext(t)
	fn, err := ctx.RegisterFunc("identity", func(_ *Context, _ Value, args []Value) (Value, error) {
		if len(args) != 1 {
			return Value{}, errors.New("want one arg")
		}
		// Returning a borrowed value must duplicate it, not dangle.
		return args[0], nil
	})
	if err != nil {
		t.Fatalf("RegisterFunc: %v", err)
	}
	global := ctx.GlobalObject()
	defer global.Free()
	global.Set("identity", fn)
	fn.Free()

	v, err := ctx.Eval(`identity({keep: 'me'}).keep`, "borrow.js")
	if err != nil {
		t.Fatalf("Eval: %v", err)
	}
	defer v.Free()
	if v.String() != "me" {
		t.Fatalf("borrowed value did not survive: %q", v.String())
	}
}
