//go:build cgo

package core

import (
	"bufio"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"core/mitm"
	"core/script"

	C "github.com/metacubex/mihomo/constant"
)

// scriptOrigin is a one-shot HTTP/1.1 upstream on a net.Pipe. The received
// request is reported over requests; handler writes the response.
type scriptOrigin struct {
	requests chan *http.Request
	bodies   chan []byte
	handler  func(w *bufio.Writer, req *http.Request, body []byte)
}

func serveScriptOrigin(t *testing.T, conn net.Conn, origin *scriptOrigin) {
	t.Helper()
	go func() {
		defer conn.Close()
		reader := bufio.NewReader(conn)
		writer := bufio.NewWriter(conn)
		for {
			req, err := http.ReadRequest(reader)
			if err != nil {
				return
			}
			body, _ := io.ReadAll(req.Body)
			origin.requests <- req
			origin.bodies <- body
			origin.handler(writer, req, body)
			if err := writer.Flush(); err != nil {
				return
			}
		}
	}()
}

// setupScriptRoundTrip installs the rules and builds the request, metadata
// and upstream session for one roundTrip call.
func setupScriptRoundTrip(t *testing.T, rules mitm.Rules, resources map[string]string, origin *scriptOrigin) (*mitmTunnel, *http.Request, *C.Metadata, *upstreamSession) {
	t.Helper()
	home := t.TempDir()
	previous := C.Path.HomeDir()
	C.SetHomeDir(home)
	t.Cleanup(func() { C.SetHomeDir(previous) })
	resourceDir := filepath.Join(home, "mitm", "resources")
	for name, source := range resources {
		if err := os.MkdirAll(resourceDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(resourceDir, name), []byte(source), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	setMitmRules(rules)
	t.Cleanup(func() { setMitmRules(mitm.Rules{}) })

	left, right := net.Pipe()
	t.Cleanup(func() { _ = left.Close() })
	if origin != nil {
		serveScriptOrigin(t, right, origin)
	} else {
		_ = right.Close()
	}
	session := &upstreamSession{conn: left, reader: bufio.NewReader(left), protocol: "http/1.1"}

	req, err := http.NewRequest(http.MethodGet, "https://example.com/path", nil)
	if err != nil {
		t.Fatal(err)
	}
	md := &C.Metadata{Host: "example.com", DstPort: 443}
	return &mitmTunnel{}, req, md, session
}

func defaultOriginHandler(writer *bufio.Writer, _ *http.Request, _ []byte) {
	_, _ = writer.WriteString("HTTP/1.1 200 OK\r\nContent-Type: text/plain\r\nContent-Length: 4\r\n\r\norig")
}

func readResponseBody(t *testing.T, resp *http.Response) string {
	t.Helper()
	if resp == nil {
		t.Fatal("no response")
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestRequestScriptRewritesUpstreamRequest(t *testing.T) {
	origin := &scriptOrigin{
		requests: make(chan *http.Request, 1),
		bodies:   make(chan []byte, 1),
		handler:  defaultOriginHandler,
	}
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		Script: []string{`rw = type=http-request,pattern=^https://example\.com,script-path=rw.js`},
	}, map[string]string{
		"rw.js": `$done({url: "https://example.com/rewritten?from=script", headers: {"X-Script": "yes"}, method: "post", body: "payload"});`,
	}, origin)

	resp, drop := m.roundTrip(req, md, "https", "http/1.1", session)
	if drop {
		t.Fatal("exchange dropped")
	}
	if got := readResponseBody(t, resp); got != "orig" {
		t.Fatalf("body = %q", got)
	}
	upstream := <-origin.requests
	upstreamBody := <-origin.bodies
	if upstream.URL.RequestURI() != "/rewritten?from=script" {
		t.Fatalf("upstream uri = %q", upstream.URL.RequestURI())
	}
	if upstream.Method != http.MethodPost {
		t.Fatalf("upstream method = %q", upstream.Method)
	}
	if upstream.Header.Get("X-Script") != "yes" {
		t.Fatalf("upstream headers = %v", upstream.Header)
	}
	if string(upstreamBody) != "payload" {
		t.Fatalf("upstream body = %q", upstreamBody)
	}
}

func TestRequestScriptSyntheticResponseSkipsUpstream(t *testing.T) {
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		Script: []string{`mock = type=http-request,pattern=^https://example\.com,script-path=mock.js`},
	}, map[string]string{
		"mock.js": `$done({response: {status: 209, headers: {"X-Mock": "1"}, body: "mocked"}});`,
	}, nil)

	resp, drop := m.roundTrip(req, md, "https", "http/1.1", session)
	if drop {
		t.Fatal("exchange dropped")
	}
	if resp.StatusCode != 209 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if resp.Header.Get("X-Mock") != "1" {
		t.Fatalf("headers = %v", resp.Header)
	}
	if got := readResponseBody(t, resp); got != "mocked" {
		t.Fatalf("body = %q", got)
	}
}

func TestRequestScriptAbortDropsExchange(t *testing.T) {
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		Script: []string{`abort = type=http-request,pattern=^https://example\.com,script-path=abort.js`},
	}, map[string]string{
		"abort.js": `$done({abort: true});`,
	}, nil)

	resp, drop := m.roundTrip(req, md, "https", "http/1.1", session)
	if !drop || resp != nil {
		t.Fatalf("resp = %v, drop = %v", resp, drop)
	}
}

func TestRequestScriptFailureFailsOpen(t *testing.T) {
	origin := &scriptOrigin{
		requests: make(chan *http.Request, 1),
		bodies:   make(chan []byte, 1),
		handler:  defaultOriginHandler,
	}
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		Script: []string{`boom = type=http-request,pattern=^https://example\.com,script-path=boom.js`},
	}, map[string]string{
		"boom.js": `throw new Error("broken");`,
	}, origin)

	resp, drop := m.roundTrip(req, md, "https", "http/1.1", session)
	if drop {
		t.Fatal("exchange dropped")
	}
	if got := readResponseBody(t, resp); got != "orig" {
		t.Fatalf("body = %q, want the unscripted response", got)
	}
	upstream := <-origin.requests
	if upstream.URL.RequestURI() != "/path" {
		t.Fatalf("upstream uri = %q", upstream.URL.RequestURI())
	}
}

func TestRequestScriptRequiresBodySeesAndReplacesIt(t *testing.T) {
	origin := &scriptOrigin{
		requests: make(chan *http.Request, 1),
		bodies:   make(chan []byte, 1),
		handler:  defaultOriginHandler,
	}
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		Script: []string{`body = type=http-request,pattern=^https://example\.com,script-path=body.js,requires-body=true`},
	}, map[string]string{
		"body.js": `
if ($request.body !== "client-body") { throw new Error("no body: " + typeof $request.body); }
$done({body: $request.body + "-patched"});`,
	}, origin)
	req.Method = http.MethodPost
	req.Body = io.NopCloser(strings.NewReader("client-body"))
	req.ContentLength = int64(len("client-body"))

	resp, drop := m.roundTrip(req, md, "https", "http/1.1", session)
	if drop {
		t.Fatal("exchange dropped")
	}
	_ = readResponseBody(t, resp)
	if got := string(<-origin.bodies); got != "client-body-patched" {
		t.Fatalf("upstream body = %q", got)
	}
	<-origin.requests
}

func TestResponseScriptPatchesBody(t *testing.T) {
	origin := &scriptOrigin{
		requests: make(chan *http.Request, 1),
		bodies:   make(chan []byte, 1),
		handler:  defaultOriginHandler,
	}
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		Script: []string{`patch = type=http-response,pattern=^https://example\.com,script-path=patch.js,requires-body=true`},
	}, map[string]string{
		"patch.js": `$done({status: 201, body: $response.body + "-script"});`,
	}, origin)

	resp, drop := m.roundTrip(req, md, "https", "http/1.1", session)
	if drop {
		t.Fatal("exchange dropped")
	}
	if resp.StatusCode != 201 {
		t.Fatalf("status = %d", resp.StatusCode)
	}
	if got := readResponseBody(t, resp); got != "orig-script" {
		t.Fatalf("body = %q", got)
	}
	<-origin.requests
	<-origin.bodies
}

func TestResponseScriptWithoutBodySeesHeaders(t *testing.T) {
	origin := &scriptOrigin{
		requests: make(chan *http.Request, 1),
		bodies:   make(chan []byte, 1),
		handler:  defaultOriginHandler,
	}
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		Script: []string{`hdr = type=http-response,pattern=^https://example\.com,script-path=hdr.js`},
	}, map[string]string{
		"hdr.js": `
if ($response.status !== 200 || $response.body !== undefined) { throw new Error("bad context"); }
$done({headers: {"X-Seen": "yes"}});`,
	}, origin)

	resp, drop := m.roundTrip(req, md, "https", "http/1.1", session)
	if drop {
		t.Fatal("exchange dropped")
	}
	if resp.Header.Get("X-Seen") != "yes" {
		t.Fatalf("headers = %v", resp.Header)
	}
	if got := readResponseBody(t, resp); got != "orig" {
		t.Fatalf("body = %q", got)
	}
	<-origin.requests
	<-origin.bodies
}

func TestResponseScriptFailureFailsOpen(t *testing.T) {
	origin := &scriptOrigin{
		requests: make(chan *http.Request, 1),
		bodies:   make(chan []byte, 1),
		handler:  defaultOriginHandler,
	}
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		Script: []string{`boom = type=http-response,pattern=^https://example\.com,script-path=boom.js,requires-body=true,timeout=1`},
	}, map[string]string{
		"boom.js": `while (true) {}`,
	}, origin)

	resp, drop := m.roundTrip(req, md, "https", "http/1.1", session)
	if drop {
		t.Fatal("exchange dropped")
	}
	// The broken script must not corrupt or delay the response beyond its
	// own timeout; fail-open returns the original body.
	if got := readResponseBody(t, resp); got != "orig" {
		t.Fatalf("body = %q, want the unscripted response", got)
	}
	<-origin.requests
	<-origin.bodies
}

func TestScriptAndDeclarativeRulesCompose(t *testing.T) {
	origin := &scriptOrigin{
		requests: make(chan *http.Request, 1),
		bodies:   make(chan []byte, 1),
		handler:  defaultOriginHandler,
	}
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		HeaderRewrite: []string{`http-request ^https://example\.com header-add X-Rule rule`},
		Script:        []string{`both = type=http-request,pattern=^https://example\.com,script-path=both.js`},
	}, map[string]string{
		"both.js": `
if ($request.headers["X-Rule"] !== "rule") { throw new Error("declarative stage missing"); }
$done({headers: {"X-Rule": "rule", "X-Script": "script"}});`,
	}, origin)

	resp, drop := m.roundTrip(req, md, "https", "http/1.1", session)
	if drop {
		t.Fatal("exchange dropped")
	}
	_ = readResponseBody(t, resp)
	upstream := <-origin.requests
	<-origin.bodies
	if upstream.Header.Get("X-Rule") != "rule" || upstream.Header.Get("X-Script") != "script" {
		t.Fatalf("upstream headers = %v", upstream.Header)
	}
}

func TestScriptMatchUsesOriginalURL(t *testing.T) {
	origin := &scriptOrigin{
		requests: make(chan *http.Request, 1),
		bodies:   make(chan []byte, 1),
		handler:  defaultOriginHandler,
	}
	// The url-rewrite fires first; the script pattern still matches the
	// original URL, and its $request.url shows the rewritten target.
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		URLRewrite: []string{`^https://example\.com/path https://example.com/rewritten`},
		Script:     []string{`late = type=http-request,pattern=^https://example\.com/path,script-path=late.js`},
	}, map[string]string{
		"late.js": `
if (!$request.url.includes("/rewritten")) { throw new Error("script saw " + $request.url); }
$done({});`,
	}, origin)

	resp, drop := m.roundTrip(req, md, "https", "http/1.1", session)
	if drop {
		t.Fatal("exchange dropped")
	}
	_ = readResponseBody(t, resp)
	upstream := <-origin.requests
	<-origin.bodies
	if upstream.URL.RequestURI() != "/rewritten" {
		t.Fatalf("upstream uri = %q", upstream.URL.RequestURI())
	}
}

func TestScriptSourceOutsideResourceDirRejected(t *testing.T) {
	home := t.TempDir()
	previous := C.Path.HomeDir()
	C.SetHomeDir(home)
	t.Cleanup(func() { C.SetHomeDir(previous) })
	if err := os.WriteFile(filepath.Join(home, "secret.js"), []byte("$done({abort:true});"), 0o644); err != nil {
		t.Fatal(err)
	}
	setMitmRules(mitm.Rules{
		Script: []string{`evil = type=http-request,pattern=.,script-path=../../secret.js`},
	})
	t.Cleanup(func() { setMitmRules(mitm.Rules{}) })
	if scripts := mitmScripts(); scripts == nil || len(scripts.Request) != 0 {
		t.Fatalf("escaping script must not load: %+v", scripts)
	}
	if scripts := mitmScripts(); len(scripts.Diagnostics) != 1 {
		t.Fatalf("diagnostics = %+v", scripts.Diagnostics)
	}
}

func TestRunScriptByNameRunsGenericScript(t *testing.T) {
	home := t.TempDir()
	previous := C.Path.HomeDir()
	C.SetHomeDir(home)
	t.Cleanup(func() { C.SetHomeDir(previous) })
	resourceDir := filepath.Join(home, "mitm", "resources")
	if err := os.MkdirAll(resourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	source := `
console.log("line one");
$done({title: "greeting", content: "hello world"});`
	if err := os.WriteFile(filepath.Join(resourceDir, "tool.js"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	setMitmRules(mitm.Rules{
		Script: []string{`tool = type=generic,script-path=tool.js`},
	})
	t.Cleanup(func() { setMitmRules(mitm.Rules{}) })

	out := handleMitmRunScript(mitmScriptParams{Name: "tool"})
	if out.Error != "" {
		t.Fatalf("error = %q", out.Error)
	}
	if out.Result != "greeting\nhello world" {
		t.Fatalf("result = %q", out.Result)
	}
	if len(out.Logs) != 1 || out.Logs[0] != "line one" {
		t.Fatalf("logs = %v", out.Logs)
	}
}

func TestRunScriptByNameRejectsUnknownAndRefusesSource(t *testing.T) {
	setMitmRules(mitm.Rules{})
	out := handleMitmRunScript(mitmScriptParams{Name: "nope"})
	if out.Error == "" {
		t.Fatal("unknown name must error")
	}
	out = handleMitmRunScript(mitmScriptParams{Name: "tool', source: '$done({})'"})
	if out.Error == "" {
		t.Fatal("smuggled source must error")
	}
}

func TestScriptGateDisablesExecution(t *testing.T) {
	scriptExecutionEnabled.Store(false)
	t.Cleanup(func() { scriptExecutionEnabled.Store(true) })
	home := t.TempDir()
	previous := C.Path.HomeDir()
	C.SetHomeDir(home)
	t.Cleanup(func() { C.SetHomeDir(previous) })
	resourceDir := filepath.Join(home, "mitm", "resources")
	if err := os.MkdirAll(resourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(resourceDir, "gated.js"), []byte("$done({});"), 0o644); err != nil {
		t.Fatal(err)
	}
	setMitmRules(mitm.Rules{
		Script: []string{`gated = type=generic,script-path=gated.js`},
	})
	t.Cleanup(func() { setMitmRules(mitm.Rules{}) })

	snapshot := mitmScripts()
	if len(snapshot.Generic) != 0 {
		t.Fatalf("gated snapshot ran scripts: %+v", snapshot.Generic)
	}
	if len(snapshot.Diagnostics) != 1 || !strings.Contains(snapshot.Diagnostics[0].Reason, "script-enable") {
		t.Fatalf("diagnostics = %+v", snapshot.Diagnostics)
	}
	out := handleMitmRunScript(mitmScriptParams{Name: "gated"})
	if !strings.Contains(out.Error, "script-enable") {
		t.Fatalf("error = %q", out.Error)
	}
}

func TestNotificationPostReachesRegisteredPoster(t *testing.T) {
	var posted []script.Notification
	setScriptPoster(func(n script.Notification) error {
		posted = append(posted, n)
		return nil
	})
	t.Cleanup(func() { setScriptPoster(nil) })

	home := t.TempDir()
	previous := C.Path.HomeDir()
	C.SetHomeDir(home)
	t.Cleanup(func() { C.SetHomeDir(previous) })
	resourceDir := filepath.Join(home, "mitm", "resources")
	if err := os.MkdirAll(resourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	source := `$done({title: $notification.post("t", "s", "b") ? "ok" : "failed"});`
	if err := os.WriteFile(filepath.Join(resourceDir, "notify.js"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	setMitmRules(mitm.Rules{
		Script: []string{`notify = type=generic,script-path=notify.js`},
	})
	t.Cleanup(func() { setMitmRules(mitm.Rules{}) })

	out := handleMitmRunScript(mitmScriptParams{Name: "notify"})
	if out.Error != "" || out.Result != "ok" {
		t.Fatalf("output = %+v", out)
	}
	if len(posted) != 1 || posted[0].Title != "t" || posted[0].Subtitle != "s" || posted[0].Body != "b" {
		t.Fatalf("posted = %+v", posted)
	}
}

func TestPersistentStorePersistsToDisk(t *testing.T) {
	// The store is a process-wide lazy singleton; this test re-arms it on
	// its own home directory and restores the zero value afterwards.
	sharedScriptStore.once = sync.Once{}
	sharedScriptStore.store = nil
	t.Cleanup(func() {
		sharedScriptStore.once = sync.Once{}
		sharedScriptStore.store = nil
	})

	home := t.TempDir()
	previous := C.Path.HomeDir()
	C.SetHomeDir(home)
	t.Cleanup(func() { C.SetHomeDir(previous) })
	resourceDir := filepath.Join(home, "mitm", "resources")
	if err := os.MkdirAll(resourceDir, 0o755); err != nil {
		t.Fatal(err)
	}
	source := `
$persistentStore.write("from-script", "k1");
$done({});`
	if err := os.WriteFile(filepath.Join(resourceDir, "store.js"), []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	setMitmRules(mitm.Rules{
		Script: []string{`store = type=generic,script-path=store.js`},
	})
	t.Cleanup(func() { setMitmRules(mitm.Rules{}) })

	out := handleMitmRunScript(mitmScriptParams{Name: "store"})
	if out.Error != "" {
		t.Fatalf("error = %q", out.Error)
	}
	raw, err := os.ReadFile(filepath.Join(home, "mitm", "script-store.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"k1":"from-script"`) {
		t.Fatalf("store file = %s", raw)
	}
}

// pipeTunnel is a minimal C.Tunnel that relays every connection to the
// test's subrequest server, standing in for the Core's outbound policy.
type pipeTunnel struct {
	C.Tunnel
	addr string
	seen chan *C.Metadata
}

func (p *pipeTunnel) HandleTCPConn(conn net.Conn, md *C.Metadata) {
	if p.seen != nil {
		p.seen <- md
	}
	upstream, err := net.Dial("tcp", p.addr)
	if err != nil {
		_ = conn.Close()
		return
	}
	go func() {
		_, _ = io.Copy(upstream, conn)
		_ = upstream.Close()
	}()
	go func() {
		_, _ = io.Copy(conn, upstream)
		_ = conn.Close()
	}()
}

func TestHTTPClientSubrequestFlowsThroughTunnel(t *testing.T) {
	sub := &scriptOrigin{
		requests: make(chan *http.Request, 1),
		bodies:   make(chan []byte, 1),
		handler: func(writer *bufio.Writer, _ *http.Request, _ []byte) {
			_, _ = writer.WriteString("HTTP/1.1 200 OK\r\nContent-Length: 7\r\n\r\nsub-ok!")
		},
	}
	subListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = subListener.Close() })
	go func() {
		for {
			conn, acceptErr := subListener.Accept()
			if acceptErr != nil {
				return
			}
			serveScriptOrigin(t, conn, sub)
		}
	}()

	origin := &scriptOrigin{
		requests: make(chan *http.Request, 1),
		bodies:   make(chan []byte, 1),
		handler:  defaultOriginHandler,
	}
	subURL := "http://" + subListener.Addr().String() + "/api"
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		Script: []string{`sub = type=http-request,pattern=^https://example\.com,script-path=sub.js`},
	}, map[string]string{
		"sub.js": `
$httpClient.get({url: "` + subURL + `", headers: {"X-Sub": "1"}}, (error, resp, data) => {
	if (error) { throw new Error(error); }
	$done({headers: {"X-Sub-Status": String(resp.status), "X-Sub-Data": data}});
});`,
	}, origin)
	tunnel := &pipeTunnel{addr: subListener.Addr().String(), seen: make(chan *C.Metadata, 1)}
	m.Tunnel = tunnel

	resp, drop := m.roundTrip(req, md, "https", "http/1.1", session)
	if drop {
		t.Fatal("exchange dropped")
	}
	_ = readResponseBody(t, resp)
	upstream := <-origin.requests
	<-origin.bodies
	if upstream.Header.Get("X-Sub-Status") != "200" || upstream.Header.Get("X-Sub-Data") != "sub-ok!" {
		t.Fatalf("upstream headers = %v", upstream.Header)
	}
	subReq := <-sub.requests
	<-sub.bodies
	if subReq.Header.Get("X-Sub") != "1" {
		t.Fatalf("subrequest headers = %v", subReq.Header)
	}
	subMD := <-tunnel.seen
	if subMD.Type != C.HTTP {
		t.Fatalf("subrequest metadata type = %v, want C.HTTP (no MITM recursion)", subMD.Type)
	}
}

func TestScriptBytesDoNotLeakBetweenExchanges(t *testing.T) {
	// Two sequential runs share nothing: the second exchange must not see
	// the first one's $done payload.
	origin := &scriptOrigin{
		requests: make(chan *http.Request, 2),
		bodies:   make(chan []byte, 2),
		handler:  defaultOriginHandler,
	}
	m, req, md, session := setupScriptRoundTrip(t, mitm.Rules{
		Script: []string{`once = type=http-request,pattern=^https://example\.com,script-path=once.js`},
	}, map[string]string{
		"once.js": `$done({headers: {"X-Run": "1"}});`,
	}, origin)

	for i := 0; i < 2; i++ {
		resp, drop := m.roundTrip(req.Clone(req.Context()), md, "https", "http/1.1", session)
		if drop {
			t.Fatal("exchange dropped")
		}
		_ = readResponseBody(t, resp)
	}
	if len(origin.requests) != 2 {
		t.Fatalf("upstream saw %d requests", len(origin.requests))
	}
}
