package script

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
)

// knownEvent reports whether the scheduler will ever dispatch this name.
func knownEvent(name string) bool {
	switch name {
	case EventNetworkChanged, EventEngineStarted, EventProfileReloaded, EventNotification:
		return true
	}
	return false
}

// Snapshot is the compiled, immutable set of scripts from one configuration
// load. Like the declarative engine it is shared by every exchange and never
// mutated after Compile returns.
type Snapshot struct {
	Request     []*Entry
	Response    []*Entry
	Cron        []*Entry
	Events      map[string][]*Entry
	Generic     []*Entry
	Diagnostics []SnapshotDiagnostic
}

// Entry is one script whose pattern and source are ready to run.
type Entry struct {
	Spec    Spec
	Pattern *regexp2.Regexp
}

// SnapshotDiagnostic mirrors mitm.Diagnostic for the script list; keeping a
// local type avoids a package cycle with the engine.
type SnapshotDiagnostic struct {
	List   string `json:"list"`
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

// scriptMatchTimeout bounds one pattern evaluation, same as the engine.
const scriptMatchTimeout = 200 * time.Millisecond

// maxSourceBytes refuses absurd script files before they reach the engine.
const maxSourceBytes = 1 << 20

// Compile parses every script-list line, loads the referenced source from
// resourceDir and groups the entries by type. Bad lines become diagnostics;
// a script that cannot be loaded never executes. With enabled false every
// line becomes a diagnostic and nothing executes: the profile author sees
// the gate instead of a silent no-op.
func Compile(lines []string, resourceDir string, enabled bool) *Snapshot {
	s := &Snapshot{Events: map[string][]*Entry{}}
	for i, line := range lines {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if !enabled {
			s.Diagnostics = append(s.Diagnostics, SnapshotDiagnostic{List: "script", Index: i, Reason: "script execution is disabled (mitm script-enable)"})
			continue
		}
		spec, err := ParseLine(line)
		if err != nil {
			s.Diagnostics = append(s.Diagnostics, SnapshotDiagnostic{List: "script", Index: i, Reason: err.Error()})
			continue
		}
		entry, reason := s.load(spec, resourceDir)
		if reason != "" {
			s.Diagnostics = append(s.Diagnostics, SnapshotDiagnostic{List: "script", Index: i, Reason: reason})
			continue
		}
		switch spec.Type {
		case TypeHTTPRequest:
			s.Request = append(s.Request, entry)
		case TypeHTTPResponse:
			s.Response = append(s.Response, entry)
		case TypeCron:
			s.Cron = append(s.Cron, entry)
		case TypeEvent:
			s.Events[spec.Event] = append(s.Events[spec.Event], entry)
		case TypeGeneric:
			s.Generic = append(s.Generic, entry)
		}
	}
	return s
}

func (s *Snapshot) load(spec Spec, resourceDir string) (*Entry, string) {
	entry := &Entry{Spec: spec}
	if spec.Type == TypeHTTPRequest || spec.Type == TypeHTTPResponse {
		re, err := regexp2.Compile(spec.Pattern, regexp2.None)
		if err != nil {
			return nil, "invalid pattern: " + err.Error()
		}
		re.MatchTimeout = scriptMatchTimeout
		entry.Pattern = re
	}
	if spec.Type == TypeCron {
		if _, err := ParseCron(spec.Cronexp); err != nil {
			return nil, "invalid cron expression: " + err.Error()
		}
	}
	if spec.Type == TypeEvent && !knownEvent(spec.Event) {
		return nil, "unknown event name " + strconv.Quote(spec.Event)
	}
	// The path is confined to the resource directory; a hostile profile must
	// not read outside it.
	clean := filepath.Clean(spec.Path)
	if filepath.IsAbs(clean) || clean == ".." || strings.HasPrefix(clean, ".."+string(filepath.Separator)) {
		return nil, fmt.Sprintf("script path %q escapes the resource directory", spec.Path)
	}
	full := filepath.Join(resourceDir, clean)
	info, err := os.Stat(full)
	if err != nil {
		return nil, "script source unreadable: " + err.Error()
	}
	if info.Size() > maxSourceBytes {
		return nil, fmt.Sprintf("script source exceeds %d bytes", maxSourceBytes)
	}
	data, err := os.ReadFile(full)
	if err != nil {
		return nil, "script source unreadable: " + err.Error()
	}
	sum := sha256.Sum256(data)
	entry.Spec.Source = string(data)
	entry.Spec.Hash = hex.EncodeToString(sum[:])
	return entry, ""
}

func matchEntry(re *regexp2.Regexp, rawURL string) bool {
	matched, err := re.MatchString(rawURL)
	return err == nil && matched
}

// MatchRequest returns the first request script matching rawURL, matching
// the original URL exactly like the declarative rules.
func (s *Snapshot) MatchRequest(rawURL string) *Entry {
	if s == nil {
		return nil
	}
	for _, entry := range s.Request {
		if matchEntry(entry.Pattern, rawURL) {
			return entry
		}
	}
	return nil
}

// MatchResponse returns the first response script matching rawURL.
func (s *Snapshot) MatchResponse(rawURL string) *Entry {
	if s == nil {
		return nil
	}
	for _, entry := range s.Response {
		if matchEntry(entry.Pattern, rawURL) {
			return entry
		}
	}
	return nil
}

// Find returns the named script of one type, for manual runs.
func (s *Snapshot) Find(name string) *Entry {
	if s == nil {
		return nil
	}
	groups := [][]*Entry{s.Generic, s.Cron, s.Request, s.Response}
	for _, group := range groups {
		for _, entry := range group {
			if entry.Spec.Name == name {
				return entry
			}
		}
	}
	for _, group := range s.Events {
		for _, entry := range group {
			if entry.Spec.Name == name {
				return entry
			}
		}
	}
	return nil
}

// Empty reports whether the snapshot holds no runnable script at all; the
// scheduler and the tunnel use it to skip every script code path.
func (s *Snapshot) Empty() bool {
	return s == nil || (len(s.Request) == 0 && len(s.Response) == 0 &&
		len(s.Cron) == 0 && len(s.Events) == 0 && len(s.Generic) == 0)
}
