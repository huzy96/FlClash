//go:build cgo

package script

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

type mockExecutor struct {
	mu       sync.Mutex
	requests []Subrequest
	respond  func(Subrequest) Subresult
}

func (m *mockExecutor) Do(_ context.Context, req Subrequest, callback func(Subresult)) {
	m.mu.Lock()
	m.requests = append(m.requests, req)
	m.mu.Unlock()
	respond := m.respond
	if respond == nil {
		respond = func(Subrequest) Subresult {
			return Subresult{Response: &SubResponse{Status: 200, Headers: map[string][]string{}, Body: []byte("ok")}}
		}
	}
	go func() { callback(respond(req)) }()
}

type mockStore struct {
	mu   sync.Mutex
	data map[string]string
}

func (m *mockStore) Read(key string) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.data[key]
	return v, ok
}

func (m *mockStore) Write(key, value string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.data == nil {
		m.data = map[string]string{}
	}
	m.data[key] = value
	return true
}

func (m *mockStore) Delete(key string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.data, key)
	return true
}

type mockNotifier struct {
	mu    sync.Mutex
	posts []Notification
	err   error
}

func (m *mockNotifier) Post(n Notification) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.posts = append(m.posts, n)
	return m.err
}

func runScript(t *testing.T, cfg Config) (Result, error) {
	t.Helper()
	if cfg.Timeout == 0 {
		cfg.Timeout = 5 * time.Second
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return Run(ctx, cfg)
}

func failureReason(err error) string {
	var failure *Failure
	if errors.As(err, &failure) {
		return failure.Reason
	}
	return ""
}

func TestDoneWithNoChanges(t *testing.T) {
	res, err := runScript(t, Config{Source: `$done();`, Trigger: TriggerGeneric})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "" || res.Body != nil || res.Headers != nil {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestGenericResultTitleContent(t *testing.T) {
	res, err := runScript(t, Config{
		Source:  `$done({title: "hello", content: "world"});`,
		Trigger: TriggerGeneric,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "hello" || res.Content != "world" {
		t.Fatalf("result = %+v", res)
	}
}

func TestRequestRewriteResult(t *testing.T) {
	res, err := runScript(t, Config{
		Trigger: TriggerHTTPRequest,
		Request: &HTTPContext{URL: "https://example.com/a", Method: "GET", Headers: map[string][]string{"X-Orig": {"1"}}},
		Source: `
if ($request.url !== "https://example.com/a") { throw new Error("bad $request"); }
$done({url: "https://example.com/b?q=1", method: "post", headers: {"X-New": "2"}, body: "payload"});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.URL == nil || *res.URL != "https://example.com/b?q=1" {
		t.Fatalf("url = %v", res.URL)
	}
	if res.Method == nil || *res.Method != "POST" {
		t.Fatalf("method = %v", res.Method)
	}
	if got := res.Headers["X-New"]; len(got) != 1 || got[0] != "2" {
		t.Fatalf("headers = %v", res.Headers)
	}
	if string(res.Body) != "payload" {
		t.Fatalf("body = %q", res.Body)
	}
}

func TestRequestSyntheticResponse(t *testing.T) {
	res, err := runScript(t, Config{
		Trigger: TriggerHTTPRequest,
		Request: &HTTPContext{URL: "https://example.com/", Method: "GET"},
		Source:  `$done({response: {status: 418, headers: {"X-Tea": "green"}, body: "short"}});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Synthetic == nil || res.Synthetic.Status != 418 || string(res.Synthetic.Body) != "short" {
		t.Fatalf("synthetic = %+v", res.Synthetic)
	}
}

func TestRequestAbort(t *testing.T) {
	res, err := runScript(t, Config{
		Trigger: TriggerHTTPRequest,
		Request: &HTTPContext{URL: "https://example.com/", Method: "GET"},
		Source:  `$done({abort: true});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Abort {
		t.Fatal("abort not set")
	}
}

func TestResponseRewriteResult(t *testing.T) {
	res, err := runScript(t, Config{
		Trigger:  TriggerHTTPResponse,
		Response: &ResponseContext{Status: 200, Headers: map[string][]string{}, Body: []byte("orig"), HasBody: true},
		Source: `
if ($response.status !== 200 || $response.body !== "orig") { throw new Error("bad $response"); }
$done({status: 201, body: "patched"});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Status == nil || *res.Status != 201 {
		t.Fatalf("status = %v", res.Status)
	}
	if string(res.Body) != "patched" {
		t.Fatalf("body = %q", res.Body)
	}
}

func TestBinaryBodyRoundTrip(t *testing.T) {
	res, err := runScript(t, Config{
		Trigger:  TriggerHTTPResponse,
		Response: &ResponseContext{Status: 200, Body: []byte{0xff, 0x00, 0x41}, Binary: true, HasBody: true},
		Source: `
if (!($response.body instanceof Uint8Array)) { throw new Error("not binary"); }
$response.body[1] = 0x42;
$done({body: $response.body});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Body) != 3 || res.Body[0] != 0xff || res.Body[1] != 0x42 || res.Body[2] != 0x41 {
		t.Fatalf("body = %v", res.Body)
	}
}

func TestDoneTwiceInvalidates(t *testing.T) {
	_, err := runScript(t, Config{
		Source:  `try { $done({}); $done({}); } catch (e) {}`,
		Trigger: TriggerGeneric,
	})
	if failureReason(err) != ReasonDoneTwice {
		t.Fatalf("err = %v, want %s", err, ReasonDoneTwice)
	}
}

func TestMissingDoneFails(t *testing.T) {
	_, err := runScript(t, Config{Source: `const x = 1;`, Trigger: TriggerGeneric})
	if failureReason(err) != ReasonNoDone {
		t.Fatalf("err = %v, want %s", err, ReasonNoDone)
	}
}

func TestExceptionFails(t *testing.T) {
	_, err := runScript(t, Config{Source: `throw new Error("boom");`, Trigger: TriggerGeneric})
	if failureReason(err) != ReasonException {
		t.Fatalf("err = %v, want %s", err, ReasonException)
	}
}

func TestMalformedDonePayloadFails(t *testing.T) {
	_, err := runScript(t, Config{Source: `$done([1, 2, 3]);`, Trigger: TriggerGeneric})
	if failureReason(err) != ReasonException {
		t.Fatalf("err = %v, want %s", err, ReasonException)
	}
}

func TestInfiniteLoopHitsDeadline(t *testing.T) {
	start := time.Now()
	_, err := runScript(t, Config{
		Source:  `while (true) {}`,
		Trigger: TriggerGeneric,
		Timeout: 150 * time.Millisecond,
	})
	if failureReason(err) != ReasonTimeout {
		t.Fatalf("err = %v, want %s", err, ReasonTimeout)
	}
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("interrupt took %s", elapsed)
	}
}

func TestAsyncScriptHitsDeadline(t *testing.T) {
	_, err := runScript(t, Config{
		Source:  `setTimeout(() => $done({}), 60000);`,
		Trigger: TriggerGeneric,
		Timeout: 150 * time.Millisecond,
	})
	if failureReason(err) != ReasonTimeout {
		t.Fatalf("err = %v, want %s", err, ReasonTimeout)
	}
}

func TestSetTimeoutFires(t *testing.T) {
	res, err := runScript(t, Config{
		Source:  `setTimeout((a, b) => $done({title: a + b}), 10, "ti", "tle");`,
		Trigger: TriggerGeneric,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "title" {
		t.Fatalf("title = %q", res.Title)
	}
}

func TestClearTimeoutPreventsFire(t *testing.T) {
	res, err := runScript(t, Config{
		Source: `
const id = setTimeout(() => $done({title: "bad"}), 5);
clearTimeout(id);
setTimeout(() => $done({title: "ok"}), 30);`,
		Trigger: TriggerGeneric,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "ok" {
		t.Fatalf("title = %q", res.Title)
	}
}

func TestHTTPClientSuccess(t *testing.T) {
	executor := &mockExecutor{}
	res, err := runScript(t, Config{
		Trigger:  TriggerGeneric,
		Executor: executor,
		Source: `
$httpClient.get("https://api.example.com/x", (error, resp, data) => {
	if (error) { throw new Error(error); }
	$done({title: resp.status + ":" + data});
});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "200:ok" {
		t.Fatalf("title = %q", res.Title)
	}
	executor.mu.Lock()
	defer executor.mu.Unlock()
	if len(executor.requests) != 1 || executor.requests[0].Method != "GET" {
		t.Fatalf("requests = %+v", executor.requests)
	}
}

func TestHTTPClientRequestObject(t *testing.T) {
	executor := &mockExecutor{respond: func(req Subrequest) Subresult {
		if req.Method != "POST" || req.Headers["X-A"][0] != "1" || string(req.Body) != "b" || req.Timeout != 3*time.Second {
			return Subresult{Err: errors.New("bad subrequest")}
		}
		return Subresult{Response: &SubResponse{Status: 201, Headers: map[string][]string{"Set-Cookie": {"a=1", "b=2"}}, Body: []byte("done")}}
	}}
	res, err := runScript(t, Config{
		Trigger:  TriggerGeneric,
		Executor: executor,
		Source: `
$httpClient.post({url: "https://api.example.com/p", headers: {"X-A": "1"}, body: "b", timeout: 3}, (error, resp, data) => {
	if (error) { throw new Error(error); }
	if (!Array.isArray(resp.headers["Set-Cookie"]) || resp.headers["Set-Cookie"].length !== 2) { throw new Error("headers lost"); }
	$done({title: resp.status + ":" + data});
});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "201:done" {
		t.Fatalf("title = %q", res.Title)
	}
}

func TestHTTPClientErrorPayload(t *testing.T) {
	executor := &mockExecutor{respond: func(Subrequest) Subresult {
		return Subresult{Err: errors.New("dial tcp: refused")}
	}}
	res, err := runScript(t, Config{
		Trigger:  TriggerGeneric,
		Executor: executor,
		Source: `
$httpClient.get("https://api.example.com/", (error, resp, data) => {
	if (typeof error !== "string" || resp !== null || data !== null) { throw new Error("bad error payload"); }
	$done({title: error});
});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "dial tcp: refused" {
		t.Fatalf("title = %q", res.Title)
	}
}

func TestHTTPClientBinaryMode(t *testing.T) {
	executor := &mockExecutor{respond: func(Subrequest) Subresult {
		return Subresult{Response: &SubResponse{Status: 200, Body: []byte{0xde, 0xad}}}
	}}
	res, err := runScript(t, Config{
		Trigger:  TriggerGeneric,
		Executor: executor,
		Source: `
$httpClient.get({url: "https://api.example.com/bin", "binary-mode": true}, (error, resp, data) => {
	if (!(data instanceof Uint8Array) || data[0] !== 0xde) { throw new Error("not binary"); }
	$done({title: "bin:" + data.length});
});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "bin:2" {
		t.Fatalf("title = %q", res.Title)
	}
}

func TestHTTPClientUnavailableWithoutExecutor(t *testing.T) {
	res, err := runScript(t, Config{
		Trigger: TriggerGeneric,
		Source: `
try { $httpClient.get("https://a/", () => {}); $done({title: "no-throw"}); }
catch (e) { $done({title: "threw"}); }`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "threw" {
		t.Fatalf("title = %q", res.Title)
	}
}

func TestSubrequestCap(t *testing.T) {
	executor := &mockExecutor{respond: func(Subrequest) Subresult {
		return Subresult{Response: &SubResponse{Status: 200, Body: []byte("x")}}
	}}
	res, err := runScript(t, Config{
		Trigger:  TriggerGeneric,
		Executor: executor,
		Source: `
let pending = 0, capped = false;
const cb = () => { pending--; };
for (let i = 0; i < 8; i++) { pending++; $httpClient.get("https://a/" + i, cb); }
try { $httpClient.get("https://a/9", cb); } catch (e) { capped = true; }
setTimeout(() => $done({title: capped ? "capped" : "uncapped"}), 50);`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "capped" {
		t.Fatalf("title = %q", res.Title)
	}
}

func TestPersistentStoreRoundTrip(t *testing.T) {
	store := &mockStore{}
	res, err := runScript(t, Config{
		Trigger: TriggerGeneric,
		Store:   store,
		Spec:    Spec{Path: "tool.js"},
		Source: `
if (!$persistentStore.write("v1")) { throw new Error("write failed"); }
if ($persistentStore.read() !== "v1") { throw new Error("read mismatch"); }
$persistentStore.write({a: 1}, "obj");
if ($persistentStore.read("obj") !== '{"a":1}') { throw new Error("json mismatch"); }
$persistentStore.write(null);
if ($persistentStore.read() !== null) { throw new Error("delete failed"); }
$done({title: "store-ok"});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "store-ok" {
		t.Fatalf("title = %q", res.Title)
	}
	store.mu.Lock()
	defer store.mu.Unlock()
	if store.data["obj"] != `{"a":1}` {
		t.Fatalf("store = %v", store.data)
	}
	if _, ok := store.data["default-key:tool.js"]; ok {
		t.Fatal("default key should be deleted")
	}
}

func TestNotificationPost(t *testing.T) {
	notifier := &mockNotifier{}
	res, err := runScript(t, Config{
		Trigger:  TriggerGeneric,
		Notifier: notifier,
		Source:   `$done({title: $notification.post("t", "s", "b", {"open-url": "https://x/", clipboard: "c"}) ? "posted" : "not-posted"});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "posted" {
		t.Fatalf("title = %q", res.Title)
	}
	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	if len(notifier.posts) != 1 || notifier.posts[0].Title != "t" || notifier.posts[0].Clipboard != "c" {
		t.Fatalf("posts = %+v", notifier.posts)
	}
}

func TestNotificationForbiddenInNotificationEvent(t *testing.T) {
	notifier := &mockNotifier{}
	store := &mockStore{}
	// Event results are discarded by design, so the script reports through
	// the store side channel.
	_, err := runScript(t, Config{
		Trigger:             TriggerEvent,
		InNotificationEvent: true,
		Notifier:            notifier,
		Store:               store,
		Event:               &EventInput{Name: "notification"},
		Source: `
try { $notification.post("t"); $persistentStore.write("allowed", "outcome"); }
catch (e) { $persistentStore.write("blocked", "outcome"); }
$done({});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	outcome := store.data["outcome"]
	store.mu.Unlock()
	if outcome != "blocked" {
		t.Fatalf("outcome = %q", outcome)
	}
	notifier.mu.Lock()
	defer notifier.mu.Unlock()
	if len(notifier.posts) != 0 {
		t.Fatalf("posts = %+v", notifier.posts)
	}
}

func TestCronAndEventResultsIgnored(t *testing.T) {
	res, err := runScript(t, Config{
		Trigger: TriggerCron,
		Spec:    Spec{Type: TypeCron, Cronexp: "* * * * *", Name: "c"},
		Source: `
if ($trigger !== "cron" || $cronexp !== "* * * * *") { throw new Error("bad cron context"); }
$done({title: "ignored", body: "ignored"});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.Title != "" || res.Body != nil {
		t.Fatalf("cron result should be discarded, got %+v", res)
	}
}

func TestEventContextVisible(t *testing.T) {
	store := &mockStore{}
	_, err := runScript(t, Config{
		Trigger: TriggerEvent,
		Store:   store,
		Event:   &EventInput{Name: "network-changed", Data: map[string]any{"ssid": "café", "metered": true}},
		Source: `
if ($event.name !== "network-changed" || $event.data.ssid !== "café" || $event.data.metered !== true) { throw new Error("bad $event"); }
$persistentStore.write($event.name, "outcome");
$done({});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	store.mu.Lock()
	outcome := store.data["outcome"]
	store.mu.Unlock()
	if outcome != "network-changed" {
		t.Fatalf("outcome = %q", outcome)
	}
}

func TestConsoleLogBounded(t *testing.T) {
	var lines []string
	_, err := runScript(t, Config{
		Trigger: TriggerGeneric,
		Logger:  func(line string) { lines = append(lines, line) },
		Source: `
for (let i = 0; i < 150; i++) { console.log("line", i); }
console.warn("warned");
$done({});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(lines) != maxLogLines {
		t.Fatalf("logged %d lines, want %d", len(lines), maxLogLines)
	}
	if !strings.HasPrefix(lines[0], "line 0") {
		t.Fatalf("first line = %q", lines[0])
	}
}

func TestContextCancellationStopsRun(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	_, err := Run(ctx, Config{
		Source:  `setTimeout(() => $done({}), 30000);`,
		Trigger: TriggerGeneric,
		Timeout: 30 * time.Second,
	})
	if failureReason(err) != ReasonCancelled {
		t.Fatalf("err = %v, want %s", err, ReasonCancelled)
	}
}

func TestHeaderArrayForm(t *testing.T) {
	res, err := runScript(t, Config{
		Trigger:  TriggerHTTPResponse,
		Response: &ResponseContext{Status: 200},
		Source:   `$done({headers: [{field: "Set-Cookie", value: "a=1"}, {field: "Set-Cookie", value: "b=2"}]});`,
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Headers["Set-Cookie"]; len(got) != 2 || got[0] != "a=1" || got[1] != "b=2" {
		t.Fatalf("headers = %v", res.Headers)
	}
}

func TestInvalidHeaderRejected(t *testing.T) {
	_, err := runScript(t, Config{
		Trigger:  TriggerHTTPResponse,
		Response: &ResponseContext{Status: 200},
		Source:   `$done({headers: {"X-Bad": "line1\nline2"}});`,
	})
	if failureReason(err) != ReasonException {
		t.Fatalf("err = %v, want %s", err, ReasonException)
	}
}
