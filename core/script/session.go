package script

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"core/script/quickjs"
)

// Session resource limits. These are the pre-benchmark initial values from
// the design; the QuickJS heap limit never covers the Go side (bodies,
// subrequests, event queue), which has its own caps here.
const (
	DefaultHTTPTimeout = 10 * time.Second
	DefaultTaskTimeout = 30 * time.Second
	MemoryLimit        = 16 << 20
	StackLimit         = 256 << 10

	maxTimers      = 16
	maxSubrequests = 8
	eventQueueSize = 64
	maxLogLines    = 100
	maxLogLength   = 1024
	maxBodyBytes   = 1 << 20
	maxRedirects   = 5
	maxJobRounds   = 256
)

// Reason strings for structured diagnostics.
const (
	ReasonTimeout     = "script-timeout"
	ReasonCancelled   = "script-cancelled"
	ReasonNoDone      = "script-no-done"
	ReasonDoneTwice   = "script-done-twice"
	ReasonException   = "script-exception"
	ReasonUnavailable = "engine-unavailable"
)

// HTTPContext is the request snapshot a script sees as $request.
type HTTPContext struct {
	URL     string
	Method  string
	Headers map[string][]string
	Body    []byte
	Binary  bool
	HasBody bool
}

// ResponseContext is the response snapshot a script sees as $response.
type ResponseContext struct {
	Status  int
	Headers map[string][]string
	Body    []byte
	Binary  bool
	HasBody bool
}

// EventInput is the $event object for event-triggered scripts.
type EventInput struct {
	Name string
	Data map[string]any
}

// Subrequest is one $httpClient call, already validated.
type Subrequest struct {
	Method       string
	URL          string
	Headers      map[string][]string
	Body         []byte
	Timeout      time.Duration
	Binary       bool
	AutoRedirect bool
	AutoCookie   bool
}

// SubResponse is the bounded result of a subrequest.
type SubResponse struct {
	Status  int
	Headers map[string][]string
	Body    []byte
}

// Subresult is the callback payload of one subrequest.
type Subresult struct {
	Response *SubResponse
	Err      error
}

// Executor runs script subrequests outside the session's owner goroutine.
// Implementations route through the Core's outbound policy and must honour
// context cancellation; callbacks fire on executor goroutines and only post
// to the session's bounded queue.
type Executor interface {
	Do(ctx context.Context, req Subrequest, callback func(Subresult))
}

// Store is the global persistent key-value space shared by every script.
type Store interface {
	Read(key string) (string, bool)
	Write(key, value string) bool
	Delete(key string) bool
}

// Notification is one $notification.post call, already validated.
type Notification struct {
	Title     string
	Subtitle  string
	Body      string
	OpenURL   string
	Clipboard string
}

// Notifier hands a structured notification to the Android native layer.
type Notifier interface {
	Post(n Notification) error
}

// NotifierFunc adapts a plain function to Notifier.
type NotifierFunc func(Notification) error

// Post implements Notifier.
func (f NotifierFunc) Post(n Notification) error { return f(n) }

// Config is one session run.
type Config struct {
	Source   string
	Spec     Spec
	Trigger  string
	Event    *EventInput
	Request  *HTTPContext
	Response *ResponseContext

	Timeout  time.Duration
	Executor Executor
	Store    Store
	Notifier Notifier
	Logger   func(line string)

	// InNotificationEvent forbids $notification.post inside a notification
	// event session, breaking the notification loop.
	InNotificationEvent bool
}

// SyntheticResponse is a locally produced response from a request script.
type SyntheticResponse struct {
	Status  int
	Headers map[string][]string
	Body    []byte
}

// Result is what a finished session committed through exactly one $done.
type Result struct {
	URL       *string
	Method    *string
	Headers   map[string][]string
	Body      []byte
	Status    *int
	Synthetic *SyntheticResponse
	Abort     bool
	Title     string
	Content   string
}

type timerEntry struct {
	id       int
	callback quickjs.Value
	args     []quickjs.Value
	fireAt   time.Time
}

type pendingRequest struct {
	callback quickjs.Value
	binary   bool
	cancel   context.CancelFunc
}

type httpEvent struct {
	id  int
	res Subresult
}

// Session is one script run. All JavaScript access happens on the goroutine
// that calls Run; every other goroutine only posts to the bounded queue.
type Session struct {
	cfg      Config
	ctx      context.Context
	timeout  time.Duration
	deadline time.Time

	interrupt atomic.Bool
	wake      chan struct{}
	events    chan httpEvent

	mu           sync.Mutex
	finished     bool
	timers       map[int]*timerEntry
	nextTimerID  int
	requests     map[int]*pendingRequest
	nextReqID    int
	subrequests  int
	doneCalled   bool
	invalid      bool
	logLines     int
	result       Result
	failReason   string
	failErr      error
	executorUsed bool
	js           *quickjs.Context
}

// Run executes the script to completion and returns the committed result.
// A nil error with an empty Result means "$done with no changes".
func Run(ctx context.Context, cfg Config) (Result, error) {
	s := newSession(ctx, cfg)
	return s.run()
}

func newSession(ctx context.Context, cfg Config) *Session {
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = DefaultTaskTimeout
		if cfg.Trigger == TriggerHTTPRequest || cfg.Trigger == TriggerHTTPResponse {
			timeout = DefaultHTTPTimeout
		}
	}
	return &Session{
		cfg:      cfg,
		ctx:      ctx,
		timeout:  timeout,
		deadline: time.Now().Add(timeout),
		wake:     make(chan struct{}, 1),
		events:   make(chan httpEvent, eventQueueSize),
		timers:   map[int]*timerEntry{},
		requests: map[int]*pendingRequest{},
	}
}

// remaining caps a subrequest timeout at the session's own deadline.
func (s *Session) remaining() time.Duration {
	return time.Until(s.deadline)
}

func (s *Session) run() (Result, error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	rt, err := quickjs.NewRuntime()
	if err != nil {
		return Result{}, &Failure{Reason: ReasonUnavailable, Err: err}
	}
	defer rt.Close()
	rt.SetMemoryLimit(MemoryLimit)
	rt.SetMaxStackSize(StackLimit)
	rt.SetInterruptHandler(func() bool { return s.interrupt.Load() })

	stopWatch := s.watchDeadline()
	defer stopWatch()

	js, err := rt.NewContext()
	if err != nil {
		return Result{}, &Failure{Reason: ReasonUnavailable, Err: err}
	}
	s.js = js
	if err := s.installGlobals(js); err != nil {
		return Result{}, &Failure{Reason: ReasonUnavailable, Err: err}
	}

	if _, err := js.Eval(s.cfg.Source, s.cfg.Spec.Name); err != nil {
		if failure := s.interruptFailure(); failure != nil {
			return Result{}, failure
		}
		return Result{}, &Failure{Reason: ReasonException, Err: err}
	}

	s.loop(rt)
	s.teardown()

	if s.failErr != nil {
		return Result{}, s.failErr
	}
	if !s.doneCalled {
		return Result{}, &Failure{Reason: ReasonNoDone, Err: errors.New("script finished without calling $done")}
	}
	if s.invalid {
		return Result{}, &Failure{Reason: ReasonDoneTwice, Err: errors.New("script result was invalidated")}
	}
	return s.result, nil
}

// Failure carries a structured reason for diagnostics.
type Failure struct {
	Reason string
	Err    error
}

func (f *Failure) Error() string {
	if f.Err == nil {
		return f.Reason
	}
	return f.Reason + ": " + f.Err.Error()
}

func (f *Failure) Unwrap() error { return f.Err }

// watchDeadline arms the interrupt flag when the session deadline or the
// caller's context expires; the QuickJS interrupt handler then aborts any
// running JS, including infinite loops.
func (s *Session) watchDeadline() func() {
	ctx, cancel := context.WithDeadline(s.ctx, s.deadline)
	done := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			s.interrupt.Store(true)
			s.poke()
		case <-done:
		}
	}()
	return func() {
		close(done)
		cancel()
	}
}

// poke wakes the owner loop without carrying an event.
func (s *Session) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// postHttp delivers one subrequest completion; a full queue drops the event
// and the session deadline eventually bounds the wait.
func (s *Session) postHttp(ev httpEvent) {
	s.mu.Lock()
	if s.finished {
		s.mu.Unlock()
		return
	}
	s.mu.Unlock()
	select {
	case s.events <- ev:
	default:
	}
}

// loop drains pending jobs and waits for timer, network and cancellation
// events until $done, failure or cancellation.
func (s *Session) loop(rt *quickjs.Runtime) {
	for {
		if s.drainJobs(rt) {
			return
		}
		if s.doneCalled || s.checkInterrupt() {
			return
		}
		s.mu.Lock()
		idle := len(s.timers) == 0 && len(s.requests) == 0
		s.mu.Unlock()
		if idle {
			// No pending work and no $done: waiting would only burn the
			// deadline, so finish now and let run() report script-no-done.
			return
		}
		delay := s.nextTimerDelay()
		if delay <= 0 {
			s.fireDueTimers()
			continue
		}
		select {
		case ev := <-s.events:
			s.dispatchHTTP(ev)
		case <-time.After(delay):
			s.fireDueTimers()
		case <-s.wake:
		}
	}
}

// drainJobs runs Promise jobs until the queue empties, checking cancellation
// between rounds so a microtask storm cannot starve the deadline.
func (s *Session) drainJobs(rt *quickjs.Runtime) bool {
	for i := 0; i < maxJobRounds; i++ {
		if s.doneCalled || s.checkInterrupt() {
			return true
		}
		ran, err := rt.ExecutePendingJob()
		if err != nil {
			if failure := s.interruptFailure(); failure != nil {
				s.failErr = failure
				return true
			}
			s.fail(ReasonException, err)
			return true
		}
		if !ran {
			return false
		}
	}
	// The job queue never emptied within the round budget.
	s.fail(ReasonCancelled, errors.New("pending-job budget exhausted"))
	return true
}

// checkInterrupt turns the interrupt flag into a structured failure once.
func (s *Session) checkInterrupt() bool {
	if !s.interrupt.Load() || s.failErr != nil {
		return s.failErr != nil
	}
	s.failErr = s.interruptFailure()
	if s.failErr == nil {
		s.fail(ReasonCancelled, nil)
	}
	return true
}

// interruptFailure classifies a raised interrupt flag as deadline or
// cancellation; it returns nil when the flag is not set.
func (s *Session) interruptFailure() error {
	if !s.interrupt.Load() {
		return nil
	}
	if !time.Now().Before(s.deadline) {
		return &Failure{Reason: ReasonTimeout, Err: fmt.Errorf("exceeded %s", s.timeout)}
	}
	return &Failure{Reason: ReasonCancelled}
}

func (s *Session) fail(reason string, err error) {
	if s.failErr != nil {
		return
	}
	s.failReason = reason
	s.failErr = &Failure{Reason: reason, Err: err}
	s.interrupt.Store(true)
}

// nextTimerDelay returns the time until the earliest pending timer, capped
// so the loop rechecks cancellation even with no timers at all.
func (s *Session) nextTimerDelay() time.Duration {
	s.mu.Lock()
	var earliest time.Time
	for _, t := range s.timers {
		if earliest.IsZero() || t.fireAt.Before(earliest) {
			earliest = t.fireAt
		}
	}
	s.mu.Unlock()
	if earliest.IsZero() {
		return time.Second
	}
	delay := time.Until(earliest)
	if delay > time.Second {
		return time.Second
	}
	return delay
}

func (s *Session) fireDueTimers() {
	now := time.Now()
	var due []*timerEntry
	s.mu.Lock()
	for id, t := range s.timers {
		if !t.fireAt.After(now) {
			due = append(due, t)
			delete(s.timers, id)
		}
	}
	s.mu.Unlock()
	for _, t := range due {
		if s.doneCalled || s.interrupt.Load() {
			t.free()
			continue
		}
		s.callJS(t.callback, t.args)
		t.free()
	}
}

func (s *Session) dispatchHTTP(ev httpEvent) {
	s.mu.Lock()
	pending := s.requests[ev.id]
	delete(s.requests, ev.id)
	s.mu.Unlock()
	if pending == nil {
		return
	}
	if s.doneCalled || s.interrupt.Load() {
		pending.free()
		return
	}
	s.deliverHTTP(pending, ev.res)
	pending.free()
}

// callJS invokes a stored callback; a throw fails the session.
func (s *Session) callJS(fn quickjs.Value, args []quickjs.Value) {
	undefined := s.js.Undefined()
	defer undefined.Free()
	if _, err := fn.Call(undefined, args); err != nil {
		if failure := s.interruptFailure(); failure != nil {
			s.failErr = failure
			return
		}
		s.fail(ReasonException, err)
	}
}

func (t *timerEntry) free() {
	t.callback.Free()
	for _, arg := range t.args {
		arg.Free()
	}
}

func (p *pendingRequest) free() {
	p.callback.Free()
	if p.cancel != nil {
		p.cancel()
	}
}

// teardown cancels subrequests, drops timers and refuses late events.
func (s *Session) teardown() {
	s.mu.Lock()
	s.finished = true
	timers := s.timers
	s.timers = map[int]*timerEntry{}
	requests := s.requests
	s.requests = map[int]*pendingRequest{}
	s.mu.Unlock()
	for _, t := range timers {
		t.free()
	}
	for _, p := range requests {
		p.free()
	}
}

// log forwards one bounded console line.
func (s *Session) log(prefix string, args []quickjs.Value) {
	if s.cfg.Logger == nil || s.logLines >= maxLogLines {
		return
	}
	s.logLines++
	parts := make([]string, 0, len(args))
	for _, arg := range args {
		parts = append(parts, arg.String())
	}
	line := strings.Join(parts, " ")
	if len(line) > maxLogLength {
		line = line[:maxLogLength]
	}
	s.cfg.Logger(prefix + line)
}

// installGlobals registers every host API the subset exposes.
func (s *Session) installGlobals(js *quickjs.Context) error {
	global := js.GlobalObject()
	defer global.Free()
	set := func(name string, v quickjs.Value) {
		global.Set(name, v)
		v.Free()
	}

	scriptObj := js.NewObject()
	setString(js, scriptObj, "name", s.cfg.Spec.Name)
	setString(js, scriptObj, "path", s.cfg.Spec.Path)
	setString(js, scriptObj, "type", s.cfg.Spec.Type)
	scriptObj.Set("startTime", js.NewInt64(time.Now().Unix()))
	set("$script", scriptObj)

	arg, err := js.NewString(s.cfg.Spec.Argument)
	if err != nil {
		return err
	}
	set("$argument", arg)
	trigger, err := js.NewString(s.cfg.Trigger)
	if err != nil {
		return err
	}
	set("$trigger", trigger)

	if s.cfg.Spec.Type == TypeCron && s.cfg.Spec.Cronexp != "" {
		cronexp, err := js.NewString(s.cfg.Spec.Cronexp)
		if err != nil {
			return err
		}
		set("$cronexp", cronexp)
	}
	if s.cfg.Event != nil {
		event := js.NewObject()
		setString(js, event, "name", s.cfg.Event.Name)
		data, err := goToJS(js, s.cfg.Event.Data, 0)
		if err != nil {
			return err
		}
		event.Set("data", data)
		data.Free()
		set("$event", event)
	}

	if s.cfg.Request != nil {
		req, err := s.buildRequest(js, s.cfg.Request)
		if err != nil {
			return err
		}
		set("$request", req)
	}
	if s.cfg.Response != nil {
		resp, err := s.buildResponse(js, s.cfg.Response)
		if err != nil {
			return err
		}
		set("$response", resp)
	}

	done, err := js.RegisterFunc("$done", s.hostDone)
	if err != nil {
		return err
	}
	set("$done", done)

	console := js.NewObject()
	for _, level := range []string{"log", "info", "warn", "error"} {
		prefix := ""
		if level != "log" {
			prefix = level + ": "
		}
		fn, err := js.RegisterFunc("console."+level, func(js *quickjs.Context, _ quickjs.Value, args []quickjs.Value) (quickjs.Value, error) {
			s.log(prefix, args)
			return js.Undefined(), nil
		})
		if err != nil {
			return err
		}
		console.Set(level, fn)
		fn.Free()
	}
	set("console", console)

	setTimeout, err := js.RegisterFunc("setTimeout", s.hostSetTimeout)
	if err != nil {
		return err
	}
	set("setTimeout", setTimeout)
	clearTimeout, err := js.RegisterFunc("clearTimeout", s.hostClearTimeout)
	if err != nil {
		return err
	}
	set("clearTimeout", clearTimeout)

	httpClient := js.NewObject()
	for _, method := range []string{"get", "post", "put", "delete", "head", "options", "patch"} {
		verb := strings.ToUpper(method)
		fn, err := js.RegisterFunc("$httpClient."+method, func(js *quickjs.Context, _ quickjs.Value, args []quickjs.Value) (quickjs.Value, error) {
			return s.hostHTTPClient(js, verb, args)
		})
		if err != nil {
			return err
		}
		httpClient.Set(method, fn)
		fn.Free()
	}
	set("$httpClient", httpClient)

	store := js.NewObject()
	write, err := js.RegisterFunc("$persistentStore.write", s.hostStoreWrite)
	if err != nil {
		return err
	}
	store.Set("write", write)
	write.Free()
	read, err := js.RegisterFunc("$persistentStore.read", s.hostStoreRead)
	if err != nil {
		return err
	}
	store.Set("read", read)
	read.Free()
	set("$persistentStore", store)

	notification := js.NewObject()
	post, err := js.RegisterFunc("$notification.post", s.hostNotifyPost)
	if err != nil {
		return err
	}
	notification.Set("post", post)
	post.Free()
	set("$notification", notification)

	return nil
}

func setString(js *quickjs.Context, obj quickjs.Value, name, value string) {
	v, err := js.NewString(value)
	if err != nil {
		return
	}
	obj.Set(name, v)
	v.Free()
}

func (s *Session) buildRequest(js *quickjs.Context, req *HTTPContext) (quickjs.Value, error) {
	obj := js.NewObject()
	setString(js, obj, "url", req.URL)
	setString(js, obj, "method", req.Method)
	headers, err := jsHeadersFromGo(js, req.Headers)
	if err != nil {
		return quickjs.Value{}, err
	}
	obj.Set("headers", headers)
	headers.Free()
	if req.HasBody {
		body, err := jsBodyFromGo(js, req.Body, req.Binary)
		if err != nil {
			return quickjs.Value{}, err
		}
		obj.Set("body", body)
		body.Free()
	}
	return obj, nil
}

func (s *Session) buildResponse(js *quickjs.Context, resp *ResponseContext) (quickjs.Value, error) {
	obj := js.NewObject()
	obj.Set("status", js.NewInt64(int64(resp.Status)))
	headers, err := jsHeadersFromGo(js, resp.Headers)
	if err != nil {
		return quickjs.Value{}, err
	}
	obj.Set("headers", headers)
	headers.Free()
	if resp.HasBody {
		body, err := jsBodyFromGo(js, resp.Body, resp.Binary)
		if err != nil {
			return quickjs.Value{}, err
		}
		obj.Set("body", body)
		body.Free()
	}
	return obj, nil
}

// jsHeadersFromGo emits the Surge header object: a string for one value, an
// array for several, so Set-Cookie survives the round trip.
func jsHeadersFromGo(js *quickjs.Context, headers map[string][]string) (quickjs.Value, error) {
	obj := js.NewObject()
	for name, values := range headers {
		switch len(values) {
		case 0:
		case 1:
			v, err := js.NewString(values[0])
			if err != nil {
				return quickjs.Value{}, err
			}
			obj.Set(name, v)
			v.Free()
		default:
			arr, err := js.NewArray()
			if err != nil {
				return quickjs.Value{}, err
			}
			for i, value := range values {
				v, err := js.NewString(value)
				if err != nil {
					arr.Free()
					return quickjs.Value{}, err
				}
				arr.SetIndex(i, v)
				v.Free()
			}
			obj.Set(name, arr)
			arr.Free()
		}
	}
	return obj, nil
}

func jsBodyFromGo(js *quickjs.Context, body []byte, binary bool) (quickjs.Value, error) {
	if binary {
		return js.NewUint8Array(body), nil
	}
	if !utf8.Valid(body) {
		return quickjs.Value{}, errors.New("body is not valid UTF-8")
	}
	return js.NewString(string(body))
}

// goToJS converts bounded structured data (event payloads) into JS values.
func goToJS(js *quickjs.Context, value any, depth int) (quickjs.Value, error) {
	if depth > 8 {
		return quickjs.Value{}, errors.New("value nesting too deep")
	}
	switch v := value.(type) {
	case nil:
		return js.Null(), nil
	case string:
		return js.NewString(v)
	case bool:
		return js.NewBool(v), nil
	case int:
		return js.NewInt64(int64(v)), nil
	case int64:
		return js.NewInt64(v), nil
	case float64:
		return js.NewFloat64(v), nil
	case map[string]any:
		obj := js.NewObject()
		for key, item := range v {
			child, err := goToJS(js, item, depth+1)
			if err != nil {
				obj.Free()
				return quickjs.Value{}, err
			}
			obj.Set(key, child)
			child.Free()
		}
		return obj, nil
	case []any:
		arr, err := js.NewArray()
		if err != nil {
			return quickjs.Value{}, err
		}
		for i, item := range v {
			child, err := goToJS(js, item, depth+1)
			if err != nil {
				arr.Free()
				return quickjs.Value{}, err
			}
			arr.SetIndex(i, child)
			child.Free()
		}
		return arr, nil
	}
	return quickjs.Value{}, fmt.Errorf("unsupported value type %T", value)
}

// validHeaderName enforces the RFC 9110 token rule.
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	const separators = "()<>@,;:\\\"/[]?={} \t"
	return strings.IndexFunc(name, func(r rune) bool {
		return r <= 32 || r >= 127 || strings.ContainsRune(separators, r)
	}) == -1
}

func validHeaderValue(value string) bool {
	return !strings.ContainsAny(value, "\r\n")
}
