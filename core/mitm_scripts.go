package core

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strconv"
	"sync"
	"sync/atomic"

	"core/mitm"
	"core/script"

	C "github.com/metacubex/mihomo/constant"
	"github.com/metacubex/mihomo/log"
)

// scriptResourceDir holds every file a script-list line may reference.
func scriptResourceDir() string {
	return filepath.Join(C.Path.HomeDir(), "mitm", "resources")
}

// scriptExecutionEnabled is the profile-level authorization gate the host
// writes as `script-enable`; scripts default to on, matching the sibling
// engines, and a profile can opt out explicitly.
var scriptExecutionEnabled atomic.Bool

func init() {
	scriptExecutionEnabled.Store(true)
}

// sharedScriptStore is the single $persistentStore backend, opened lazily
// so tests that never touch scripts never create the file.
var sharedScriptStore struct {
	once  sync.Once
	store *script.FileStore
}

func scriptStore() script.Store {
	sharedScriptStore.once.Do(func() {
		store, err := script.OpenFileStore(filepath.Join(C.Path.HomeDir(), "mitm", "script-store.json"))
		if err != nil {
			log.Warnln("[script] persistent store opened degraded: %v", err)
		}
		sharedScriptStore.store = store
	})
	if sharedScriptStore.store == nil {
		return nil
	}
	return sharedScriptStore.store
}

// scriptPoster is the Android notification bridge, registered by the mobile
// package; nil until the app layer attaches.
var scriptPoster atomic.Value // func(script.Notification) error

func setScriptPoster(poster func(script.Notification) error) {
	scriptPoster.Store(poster)
}

// scriptNotifier adapts the registered poster to the session interface; the
// session treats a nil notifier as "posted nowhere" and returns false.
func scriptNotifier() script.Notifier {
	poster, _ := scriptPoster.Load().(func(script.Notification) error)
	if poster == nil {
		return nil
	}
	return script.NotifierFunc(poster)
}

// dispatchScriptNotificationEvent is the tap path: Android delivers the
// payload the notification was posted with.
func dispatchScriptNotificationEvent(data map[string]any) {
	scriptScheduler.DispatchEvent(script.EventNotification, data)
}

func mitmScripts() *script.Snapshot {
	mitmState.mu.Lock()
	defer mitmState.mu.Unlock()
	return mitmState.scripts
}

// runMitmScript executes one snapshot entry with the shared defaults. Store
// and Notifier stay nil until their phases land; both host functions degrade
// gracefully without them.
func runMitmScript(ctx context.Context, tunnel C.Tunnel, entry *script.Entry, cfg script.Config) (script.Result, error) {
	cfg.Spec = entry.Spec
	cfg.Source = entry.Spec.Source
	cfg.Executor = &scriptExecutor{tunnel: tunnel}
	cfg.Store = scriptStore()
	cfg.Notifier = scriptNotifier()
	if cfg.Trigger == script.TriggerEvent && cfg.Event != nil && cfg.Event.Name == script.EventNotification {
		cfg.InNotificationEvent = true
	}
	if cfg.Logger == nil {
		cfg.Logger = func(line string) {
			log.Debugln("[script] %s: %s", entry.Spec.Name, line)
		}
	}
	return script.Run(ctx, cfg)
}

// syntheticScriptResponse builds the client-visible response for a request
// script's $done({response: ...}). The status line and framing are recomputed
// here; the script's bytes are the whole body.
func syntheticScriptResponse(req *http.Request, synthetic *script.SyntheticResponse) *http.Response {
	header := http.Header{}
	for name, values := range synthetic.Headers {
		header[name] = append([]string(nil), values...)
	}
	header.Set("Content-Length", strconv.Itoa(len(synthetic.Body)))
	return &http.Response{
		Status:        fmt.Sprintf("%d %s", synthetic.Status, http.StatusText(synthetic.Status)),
		StatusCode:    synthetic.Status,
		Proto:         req.Proto,
		ProtoMajor:    req.ProtoMajor,
		ProtoMinor:    req.ProtoMinor,
		Header:        header,
		Body:          io.NopCloser(bytes.NewReader(synthetic.Body)),
		ContentLength: int64(len(synthetic.Body)),
		Request:       req,
	}
}

// recordSynthetic marks the exchange as answered locally, mirroring the
// fields the upstream path records.
func recordSynthetic(x *mitm.Exchange, id int, resp *http.Response, body []byte) {
	x.Status = resp.StatusCode
	x.Reason = resp.Status
	x.ResponseHeader = map[string][]string(resp.Header)
	x.ResponseSize = len(body)
	mitmState.store.PutBody(id, true, body)
}
