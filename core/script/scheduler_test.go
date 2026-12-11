package script

import (
	"context"
	"sync"
	"testing"
	"time"
)

type runRecord struct {
	trigger string
	event   string
}

type schedulerSpy struct {
	mu      sync.Mutex
	runs    []runRecord
	block   chan struct{}
	started chan struct{}
}

func newSchedulerSpy() *schedulerSpy {
	return &schedulerSpy{started: make(chan struct{}, 16)}
}

func (s *schedulerSpy) run(_ context.Context, entry *Entry, trigger string, event *EventInput) {
	name := ""
	if event != nil {
		name = event.Name
	}
	s.mu.Lock()
	s.runs = append(s.runs, runRecord{trigger: trigger, event: name})
	s.mu.Unlock()
	s.started <- struct{}{}
	if s.block != nil {
		<-s.block
	}
}

func (s *schedulerSpy) count(trigger string) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := 0
	for _, r := range s.runs {
		if r.trigger == trigger {
			n++
		}
	}
	return n
}

func eventEntry(name, event string) *Entry {
	return &Entry{Spec: Spec{Name: name, Type: TypeEvent, Event: event, Path: name + ".js"}}
}

func TestPublishFiresProfileReloadedAndEngineStarted(t *testing.T) {
	spy := newSchedulerSpy()
	scheduler := NewScheduler(spy.run)
	defer scheduler.Stop()
	snapshot := &Snapshot{Events: map[string][]*Entry{
		EventProfileReloaded: {eventEntry("reload", EventProfileReloaded)},
		EventEngineStarted:   {eventEntry("started", EventEngineStarted)},
	}}
	scheduler.Publish(snapshot, true)
	<-spy.started
	<-spy.started
	if got := spy.count(TriggerEvent); got != 2 {
		t.Fatalf("runs = %v", spy.runs)
	}
}

func TestPublishWithoutEngineStartFiresOnlyProfileReloaded(t *testing.T) {
	spy := newSchedulerSpy()
	scheduler := NewScheduler(spy.run)
	defer scheduler.Stop()
	snapshot := &Snapshot{Events: map[string][]*Entry{
		EventProfileReloaded: {eventEntry("reload", EventProfileReloaded)},
		EventEngineStarted:   {eventEntry("started", EventEngineStarted)},
	}}
	scheduler.Publish(snapshot, false)
	<-spy.started
	time.Sleep(50 * time.Millisecond)
	if got := spy.count(TriggerEvent); got != 1 {
		t.Fatalf("runs = %v", spy.runs)
	}
}

func TestDispatchEventPassesData(t *testing.T) {
	spy := newSchedulerSpy()
	scheduler := NewScheduler(spy.run)
	defer scheduler.Stop()
	entry := eventEntry("net", EventNetworkChanged)
	scheduler.Publish(&Snapshot{Events: map[string][]*Entry{EventNetworkChanged: {entry}}}, false)
	spy.mu.Lock()
	spy.runs = nil
	spy.mu.Unlock()
	scheduler.DispatchEvent(EventNetworkChanged, map[string]any{"ssid": "x"})
	<-spy.started
	spy.mu.Lock()
	defer spy.mu.Unlock()
	if len(spy.runs) != 1 || spy.runs[0].event != EventNetworkChanged {
		t.Fatalf("runs = %v", spy.runs)
	}
}

func TestSameScriptNeverOverlaps(t *testing.T) {
	spy := newSchedulerSpy()
	spy.block = make(chan struct{})
	scheduler := NewScheduler(spy.run)
	defer scheduler.Stop()
	entry := eventEntry("net", EventNetworkChanged)
	scheduler.Publish(&Snapshot{Events: map[string][]*Entry{EventNetworkChanged: {entry}}}, false)
	scheduler.DispatchEvent(EventNetworkChanged, nil)
	<-spy.started // the first run is now blocked
	scheduler.DispatchEvent(EventNetworkChanged, nil)
	scheduler.DispatchEvent(EventNetworkChanged, nil)
	time.Sleep(50 * time.Millisecond)
	close(spy.block)
	time.Sleep(50 * time.Millisecond)
	if got := spy.count(TriggerEvent); got != 1 {
		t.Fatalf("runs = %d, want 1 (overlap skipped)", got)
	}
}

func TestCronFiresAndStopsWithGeneration(t *testing.T) {
	spy := newSchedulerSpy()
	scheduler := NewScheduler(spy.run)
	entry := &Entry{Spec: Spec{Name: "c", Type: TypeCron, Cronexp: "*/1 * * * * *", Path: "c.js"}}
	scheduler.Publish(&Snapshot{Cron: []*Entry{entry}}, false)
	select {
	case <-spy.started:
	case <-time.After(3 * time.Second):
		t.Fatal("cron never fired")
	}
	if got := spy.count(TriggerCron); got != 1 {
		t.Fatalf("runs = %v", spy.runs)
	}
	// A new generation cancels the old timer.
	scheduler.Publish(&Snapshot{}, false)
	runs := spy.count(TriggerCron)
	time.Sleep(1500 * time.Millisecond)
	if got := spy.count(TriggerCron); got != runs {
		t.Fatalf("old generation kept firing: %d -> %d", runs, got)
	}
	scheduler.Stop()
}

func TestStopWaitsForInFlightRuns(t *testing.T) {
	spy := newSchedulerSpy()
	spy.block = make(chan struct{})
	scheduler := NewScheduler(spy.run)
	entry := eventEntry("net", EventNetworkChanged)
	scheduler.Publish(&Snapshot{Events: map[string][]*Entry{EventNetworkChanged: {entry}}}, false)
	scheduler.DispatchEvent(EventNetworkChanged, nil)
	<-spy.started
	done := make(chan struct{})
	go func() {
		scheduler.Stop()
		close(done)
	}()
	select {
	case <-done:
		t.Fatal("Stop returned while a run was in flight")
	case <-time.After(50 * time.Millisecond):
	}
	close(spy.block)
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Stop never returned")
	}
}

func TestEventDispatchCarriesPayload(t *testing.T) {
	var got *EventInput
	var wg sync.WaitGroup
	wg.Add(1)
	scheduler := NewScheduler(func(_ context.Context, _ *Entry, _ string, event *EventInput) {
		got = event
		wg.Done()
	})
	defer scheduler.Stop()
	entry := eventEntry("net", EventNetworkChanged)
	scheduler.Publish(&Snapshot{Events: map[string][]*Entry{EventNetworkChanged: {entry}}}, false)
	scheduler.DispatchEvent(EventNetworkChanged, map[string]any{"iface": "wlan0"})
	wg.Wait()
	if got == nil || got.Data["iface"] != "wlan0" {
		t.Fatalf("event = %+v", got)
	}
}
