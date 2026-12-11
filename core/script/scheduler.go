package script

import (
	"context"
	"sync"
	"time"
)

// Event names the scheduler dispatches. A profile subscribes with
// type=event,event-name=<name>.
const (
	EventNetworkChanged  = "network-changed"
	EventEngineStarted   = "engine-started"
	EventProfileReloaded = "profile-reloaded"
	EventNotification    = "notification"
)

// RunFunc executes one entry; the implementation owns logging and error
// handling. The context dies with the entry's generation.
type RunFunc func(ctx context.Context, entry *Entry, trigger string, event *EventInput)

// Scheduler owns cron timers and event dispatch for one script snapshot at a
// time. Publishing a new snapshot cancels the old generation: its timers
// stop and its in-flight runs see their context cancelled. One script never
// overlaps itself; a fire that arrives while the previous run is still
// going is skipped, never queued. Missed fires are not caught up.
type Scheduler struct {
	run RunFunc

	mu       sync.Mutex
	ctx      context.Context
	cancel   context.CancelFunc
	snapshot *Snapshot
	running  map[*Entry]bool
	wg       sync.WaitGroup
}

func NewScheduler(run RunFunc) *Scheduler {
	return &Scheduler{run: run, running: map[*Entry]bool{}}
}

// Publish replaces the active snapshot and fires profile-reloaded; with
// engineStarted it also fires engine-started, once per engine start.
func (s *Scheduler) Publish(snapshot *Snapshot, engineStarted bool) {
	ctx, cancel := context.WithCancel(context.Background())
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
	}
	s.ctx, s.cancel, s.snapshot = ctx, cancel, snapshot
	s.mu.Unlock()

	if snapshot == nil {
		return
	}
	for _, entry := range snapshot.Cron {
		schedule, err := ParseCron(entry.Spec.Cronexp)
		if err != nil || schedule.Next(time.Now()).IsZero() {
			// Bad expressions are already Compile diagnostics; an impossible
			// one (February 30) simply never arms.
			continue
		}
		s.wg.Add(1)
		go s.cronLoop(ctx, entry, schedule)
	}
	if engineStarted {
		s.dispatchLocked(EventEngineStarted, nil)
	}
	s.dispatchLocked(EventProfileReloaded, nil)
}

// DispatchEvent runs every script subscribed to name. A snapshot without
// subscribers costs one map lookup.
func (s *Scheduler) DispatchEvent(name string, data map[string]any) {
	s.dispatchLocked(name, data)
}

func (s *Scheduler) dispatchLocked(name string, data map[string]any) {
	s.mu.Lock()
	ctx, snapshot := s.ctx, s.snapshot
	s.mu.Unlock()
	if ctx == nil || snapshot == nil {
		return
	}
	entries := snapshot.Events[name]
	if len(entries) == 0 {
		return
	}
	input := &EventInput{Name: name, Data: data}
	if input.Data == nil {
		input.Data = map[string]any{}
	}
	for _, entry := range entries {
		s.launch(ctx, entry, TriggerEvent, input)
	}
}

// Stop cancels the current generation and waits for its runs to finish.
func (s *Scheduler) Stop() {
	s.mu.Lock()
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}
	s.snapshot = nil
	s.mu.Unlock()
	s.wg.Wait()
}

// cronLoop fires one entry on its schedule until the generation ends.
func (s *Scheduler) cronLoop(ctx context.Context, entry *Entry, schedule *CronSchedule) {
	defer s.wg.Done()
	for {
		next := schedule.Next(time.Now())
		if next.IsZero() {
			return
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			s.launch(ctx, entry, TriggerCron, nil)
		}
	}
}

// launch starts one run unless the same entry is still running.
func (s *Scheduler) launch(ctx context.Context, entry *Entry, trigger string, event *EventInput) {
	s.mu.Lock()
	if s.running[entry] {
		s.mu.Unlock()
		return
	}
	s.running[entry] = true
	s.wg.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.wg.Done()
		defer func() {
			s.mu.Lock()
			delete(s.running, entry)
			s.mu.Unlock()
		}()
		s.run(ctx, entry, trigger, event)
	}()
}
