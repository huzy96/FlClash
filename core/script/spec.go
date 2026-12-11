// Package script implements the Surge-subset script snapshot and the
// asynchronous session runtime: one QuickJS runtime per run, a single owner
// goroutine, bounded events and a shared deadline. The HTTP engine in
// core/mitm owns declarative rules; this package owns executable scripts.
package script

import (
	"fmt"
	"strconv"
	"strings"
	"time"
)

// Script type values accepted from the snapshot. Anything else is a
// diagnostic at compile time, never a silent alias.
const (
	TypeHTTPRequest  = "http-request"
	TypeHTTPResponse = "http-response"
	TypeCron         = "cron"
	TypeEvent        = "event"
	TypeGeneric      = "generic"
)

// Trigger values reported to the script as $trigger.
const (
	TriggerHTTPRequest  = "http-request"
	TriggerHTTPResponse = "http-response"
	TriggerCron         = "cron"
	TriggerEvent        = "event"
	TriggerGeneric      = "generic"
	TriggerManual       = "manual"
)

// Spec is one immutable script entry of a snapshot.
type Spec struct {
	Name     string `json:"name"`
	Type     string `json:"type"`
	Pattern  string `json:"pattern,omitempty"`
	Path     string `json:"path"`
	Argument string `json:"argument,omitempty"`
	Cronexp  string `json:"cronexp,omitempty"`
	Event    string `json:"event,omitempty"`

	RequiresBody   bool          `json:"requires-body,omitempty"`
	BinaryBodyMode bool          `json:"binary-body-mode,omitempty"`
	Timeout        time.Duration `json:"timeout,omitempty"`
	MaxSize        int64         `json:"max-size,omitempty"`

	// Source and Hash are filled when the snapshot loads the resource file;
	// a spec whose source cannot be read becomes a diagnostic.
	Source string `json:"-"`
	Hash   string `json:"hash,omitempty"`
}

// ParseLine reads one script-list line of the form
// `name = type=http-request,pattern=...,script-path=...`, where values that
// contain commas, equals signs or whitespace are backtick-quoted.
func ParseLine(line string) (Spec, error) {
	name, rest, ok := strings.Cut(line, "=")
	if !ok {
		return Spec{}, fmt.Errorf("expected a script name and its parameters")
	}
	spec := Spec{Name: strings.TrimSpace(name)}
	if spec.Name == "" {
		return Spec{}, fmt.Errorf("missing a script name")
	}
	params, err := splitParams(rest)
	if err != nil {
		return Spec{}, err
	}
	for key, value := range params {
		switch strings.ToLower(key) {
		case "type":
			spec.Type = strings.ToLower(value)
		case "pattern":
			spec.Pattern = value
		case "script-path":
			spec.Path = value
		case "argument":
			spec.Argument = value
		case "cronexp":
			spec.Cronexp = value
		case "event-name":
			spec.Event = value
		case "requires-body":
			spec.RequiresBody = value == "true"
		case "binary-body-mode":
			spec.BinaryBodyMode = value == "true"
		case "timeout":
			seconds, err := strconv.ParseFloat(value, 64)
			if err != nil || seconds <= 0 {
				return Spec{}, fmt.Errorf("invalid timeout %q", value)
			}
			spec.Timeout = time.Duration(seconds * float64(time.Second))
		case "max-size":
			size, err := strconv.ParseInt(value, 10, 64)
			if err != nil || size <= 0 {
				return Spec{}, fmt.Errorf("invalid max-size %q", value)
			}
			spec.MaxSize = size
		case "enable", "debug", "policy", "policy-descriptor", "engine", "img-url", "title", "subtitle", "attach":
			// Recognised but deliberately outside the supported subset;
			// they never reach execution.
		}
	}
	switch spec.Type {
	case TypeHTTPRequest, TypeHTTPResponse:
		if spec.Pattern == "" {
			return Spec{}, fmt.Errorf("missing a URL pattern")
		}
	case TypeCron:
		if spec.Cronexp == "" {
			return Spec{}, fmt.Errorf("missing a cron expression")
		}
	case TypeEvent:
		if spec.Event == "" {
			return Spec{}, fmt.Errorf("missing an event name")
		}
	case TypeGeneric:
	default:
		return Spec{}, fmt.Errorf("unsupported script type %q", spec.Type)
	}
	if spec.Path == "" {
		return Spec{}, fmt.Errorf("missing a script path")
	}
	return spec, nil
}

// splitParams splits `k=v,k=v` honouring backtick-quoted values.
func splitParams(text string) (map[string]string, error) {
	out := map[string]string{}
	var key, value strings.Builder
	var quoted, inValue bool
	flush := func() error {
		k := strings.TrimSpace(key.String())
		if k == "" && value.Len() == 0 {
			return nil
		}
		if k == "" {
			return fmt.Errorf("missing a parameter name")
		}
		out[k] = value.String()
		key.Reset()
		value.Reset()
		inValue = false
		return nil
	}
	for _, ch := range text {
		switch {
		case ch == '`':
			quoted = !quoted
		case !inValue && ch == '=':
			inValue = true
		case !quoted && ch == ',':
			if err := flush(); err != nil {
				return nil, err
			}
		case inValue:
			value.WriteRune(ch)
		default:
			key.WriteRune(ch)
		}
	}
	if quoted {
		return nil, fmt.Errorf("unterminated quoted value")
	}
	if err := flush(); err != nil {
		return nil, err
	}
	return out, nil
}
