package core

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"core/mitm"
	"core/script"

	"github.com/metacubex/mihomo/log"
	"github.com/metacubex/mihomo/tunnel"
)

// scriptScheduler runs the cron and event scripts of the current snapshot.
// Scheduled scripts route subrequests through the global tunnel, exactly
// like exchange-level scripts do through their own session's tunnel.
var scriptScheduler = script.NewScheduler(runScheduledScript)

// engineStartedForScripts arms the one engine-started dispatch per engine
// start; the next snapshot publish consumes it.
var engineStartedForScripts atomic.Bool

// notifyScriptEngineStarted fires engine-started on the live snapshot when
// one exists, or arms it for the next publish when the engine starts before
// its first configuration load.
func notifyScriptEngineStarted() {
	if snapshot := mitmScripts(); snapshot != nil && !snapshot.Empty() {
		scriptScheduler.DispatchEvent(script.EventEngineStarted, nil)
		return
	}
	engineStartedForScripts.Store(true)
}

// notifyScriptEngineStopped ends the script generation with the VPN:
// timers stop and in-flight runs are cancelled, since nothing they route
// would leave the device anyway.
func notifyScriptEngineStopped() {
	scriptScheduler.Stop()
}

func runScheduledScript(ctx context.Context, entry *script.Entry, trigger string, event *script.EventInput) {
	_, err := runMitmScript(ctx, tunnel.Tunnel, entry, script.Config{
		Trigger: trigger,
		Event:   event,
		Timeout: entry.Spec.Timeout,
	})
	if err != nil {
		log.Warnln("[script] %s (%s) failed: %v", entry.Spec.Name, trigger, err)
	}
}

// networkChangedDebounce trails Android's rapid network callbacks into one
// event per quiet window.
var networkChangedDebounce = newTrailingDebounce(500*time.Millisecond, func() {
	scriptScheduler.DispatchEvent(script.EventNetworkChanged, nil)
})

// trailingDebounce coalesces bursts into one call, delay after the last.
type trailingDebounce struct {
	mu    sync.Mutex
	delay time.Duration
	fire  func()
	timer *time.Timer
}

func newTrailingDebounce(delay time.Duration, fire func()) *trailingDebounce {
	return &trailingDebounce{delay: delay, fire: fire}
}

func (d *trailingDebounce) poke() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil {
		d.timer.Stop()
	}
	d.timer = time.AfterFunc(d.delay, d.fire)
}

func (d *trailingDebounce) stop() {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.timer != nil {
		d.timer.Stop()
		d.timer = nil
	}
}

// handleMitmRunScript runs one snapshot script by name. Arbitrary source
// never crosses this boundary: only scripts the profile declared can run,
// and manual runs of cron/event scripts still get $trigger=manual.
func handleMitmRunScript(params mitmScriptParams) mitm.ScriptOutput {
	if !scriptExecutionEnabled.Load() {
		return mitm.ScriptOutput{Logs: []string{}, Error: "script execution is disabled (mitm script-enable)"}
	}
	entry := mitmScripts().Find(params.Name)
	if entry == nil {
		return mitm.ScriptOutput{Logs: []string{}, Error: "no script named " + params.Name}
	}
	trigger := script.TriggerManual
	if entry.Spec.Type == script.TypeGeneric {
		trigger = script.TriggerGeneric
	}
	var mu sync.Mutex
	logs := []string{}
	res, err := runMitmScript(context.Background(), tunnel.Tunnel, entry, script.Config{
		Trigger: trigger,
		Timeout: entry.Spec.Timeout,
		Logger: func(line string) {
			mu.Lock()
			logs = append(logs, line)
			mu.Unlock()
		},
	})
	if err != nil {
		return mitm.ScriptOutput{Logs: logs, Error: err.Error()}
	}
	result := res.Content
	if res.Title != "" {
		if result != "" {
			result = res.Title + "\n" + result
		} else {
			result = res.Title
		}
	}
	return mitm.ScriptOutput{Logs: logs, Result: result}
}
