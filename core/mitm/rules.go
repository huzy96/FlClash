package mitm

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
)

// Rules mirrors the nine lists the host writes into the profile's mitm section.
type Rules struct {
	Hostname            []string `json:"hostname"`
	URLRewrite          []string `json:"url-rewrite"`
	HeaderRewrite       []string `json:"header-rewrite"`
	BodyRewrite         []string `json:"body-rewrite"`
	MapLocal            []string `json:"map-local"`
	RequestBodyMock     []string `json:"request-body-mock"`
	ClientSourceAddress []string `json:"client-source-address"`
	SkipVerifyHostname  []string `json:"skip-server-cert-verify-hostname"`
	Script              []string `json:"script"`
}

func (r Rules) linesOf(key string) []string {
	switch key {
	case "hostname":
		return r.Hostname
	case "url-rewrite":
		return r.URLRewrite
	case "header-rewrite":
		return r.HeaderRewrite
	case "body-rewrite":
		return r.BodyRewrite
	case "map-local":
		return r.MapLocal
	case "request-body-mock":
		return r.RequestBodyMock
	case "client-source-address":
		return r.ClientSourceAddress
	case "skip-server-cert-verify-hostname":
		return r.SkipVerifyHostname
	case "script":
		return r.Script
	}
	return nil
}

var ruleKeys = []string{
	"hostname", "url-rewrite", "header-rewrite", "body-rewrite", "map-local",
	"request-body-mock", "client-source-address", "skip-server-cert-verify-hostname", "script",
}

// Issue is one bad line in a list, keyed by its zero-based position.
type Issue struct {
	Index   int    `json:"index"`
	Message string `json:"message"`
}

var (
	urlActions = map[string]bool{
		"reject": true, "reject-img": true, "reject-dict": true, "reject-array": true,
		"reject-200": true, "transparent": true, "header": true, "url-and-header": true,
		"-": true,
	}
	headerActions = map[string]bool{
		"request-add": true, "request-del": true, "request-replace": true,
		"response-add": true, "response-del": true, "response-replace": true,
	}
	bodyActions = map[string]bool{
		"response-replace-regex": true, "request-replace-regex": true,
		"response-replace": true, "request-replace": true,
	}
)

// Validate checks every line the host sends through mitm.validate. Lines whose
// action this core cannot execute are still accepted: the host shows only real
// syntax errors, and the engine skips unsupported actions at request time.
func Validate(r Rules) map[string][]Issue {
	out := map[string][]Issue{}
	for _, key := range ruleKeys {
		for i, line := range r.linesOf(key) {
			if msg := checkLine(key, line); msg != "" {
				out[key] = append(out[key], Issue{Index: i, Message: msg})
			}
		}
	}
	return out
}

func checkLine(key, line string) string {
	if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
		return ""
	}
	fields := splitFields(line)
	if len(fields) == 0 {
		return "empty rule"
	}
	switch key {
	case "hostname", "skip-server-cert-verify-hostname":
		if _, err := hostMatcher(fields[0]); err != nil {
			return err.Error()
		}
	case "client-source-address":
		if _, _, err := net.ParseCIDR(fields[0]); err != nil {
			if net.ParseIP(strings.TrimPrefix(fields[0], "-")) == nil {
				return "expected an IP or CIDR"
			}
		}
	case "url-rewrite":
		pattern := fields[0]
		if strings.HasPrefix(pattern, "http-request-jq") || strings.HasPrefix(pattern, "http-response-jq") {
			return ""
		}
		if _, err := regexp.Compile(pattern); err != nil {
			return "invalid URL pattern: " + err.Error()
		}
		if len(fields) < 2 {
			return "expected a pattern, a replacement and an action"
		}
		action := fields[len(fields)-1]
		if !urlActions[action] && !isStatus(action) {
			return "unknown action " + action
		}
	case "header-rewrite":
		found := false
		for _, f := range fields {
			if headerActions[f] {
				found = true
				break
			}
		}
		if !found {
			return "missing a header action"
		}
	case "body-rewrite":
		if strings.HasPrefix(fields[0], "http-request-jq") || strings.HasPrefix(fields[0], "http-response-jq") {
			return ""
		}
		if _, err := regexp.Compile(fields[0]); err != nil {
			return "invalid URL pattern: " + err.Error()
		}
	case "map-local", "request-body-mock":
		if _, err := regexp.Compile(fields[0]); err != nil {
			return "invalid URL pattern: " + err.Error()
		}
	case "script":
		if len(fields) < 2 {
			return "expected a script path and its parameters"
		}
	}
	return ""
}

func isStatus(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 300 && n < 400
}

// splitFields respects the double quotes and backticks the module parser emits.
func splitFields(line string) []string {
	var fields []string
	var buf strings.Builder
	var quote rune
	for _, ch := range line {
		switch {
		case quote != 0:
			if ch == quote {
				quote = 0
			} else {
				buf.WriteRune(ch)
			}
		case ch == '"' || ch == '`':
			quote = ch
		case ch == ' ' || ch == '\t':
			if buf.Len() > 0 {
				fields = append(fields, buf.String())
				buf.Reset()
			}
		default:
			buf.WriteRune(ch)
		}
	}
	if buf.Len() > 0 {
		fields = append(fields, buf.String())
	}
	return fields
}

type hostMatch struct {
	negate  bool
	pattern *regexp.Regexp
	literal string
}

func hostMatcher(line string) (hostMatch, error) {
	name := line
	negate := strings.HasPrefix(name, "-")
	name = strings.TrimPrefix(name, "-")
	if name == "" {
		return hostMatch{}, fmt.Errorf("empty hostname")
	}
	if h, _, err := net.SplitHostPort(name); err == nil {
		name = h
	}
	if !strings.ContainsAny(name, "*?") {
		return hostMatch{negate: negate, literal: strings.ToLower(name)}, nil
	}
	quoted := regexp.QuoteMeta(name)
	quoted = strings.ReplaceAll(quoted, `\*`, `.*`)
	quoted = strings.ReplaceAll(quoted, `\?`, `.`)
	re, err := regexp.Compile("(?i)^" + quoted + "$")
	if err != nil {
		return hostMatch{}, err
	}
	return hostMatch{negate: negate, pattern: re}, nil
}

func (m hostMatch) matches(host string) bool {
	host = strings.ToLower(host)
	hit := false
	if m.pattern != nil {
		hit = m.pattern.MatchString(host)
	} else {
		hit = host == m.literal || strings.HasSuffix(host, "."+m.literal)
	}
	return hit != m.negate
}

// Engine is the compiled subset of the rules this core executes.
type Engine struct {
	rules       Rules
	hosts       []hostMatch
	urlRules    []urlRule
	headerRules []headerRule
	bodyRules   []bodyRule
	unsupported int
}

type urlRule struct {
	pattern     *regexp.Regexp
	replacement string
	action      string
	status      int
}

type headerRule struct {
	pattern *regexp.Regexp
	action  string
	header  string
	value   string
}

type bodyRule struct {
	pattern *regexp.Regexp
	action  string
	from    string
	to      string
}

func Compile(r Rules) *Engine {
	e := &Engine{rules: r}
	for _, line := range r.Hostname {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		m, err := hostMatcher(line)
		if err == nil {
			e.hosts = append(e.hosts, m)
		}
	}
	for _, line := range r.URLRewrite {
		f := splitFields(line)
		if len(f) < 3 || strings.HasPrefix(f[0], "http-") {
			e.unsupported++
			continue
		}
		re, err := regexp.Compile(f[0])
		if err != nil {
			continue
		}
		rule := urlRule{pattern: re, replacement: f[1], action: f[2]}
		if isStatus(f[2]) {
			rule.status, _ = strconv.Atoi(f[2])
		}
		e.urlRules = append(e.urlRules, rule)
	}
	for _, line := range r.HeaderRewrite {
		f := splitFields(line)
		for i, field := range f {
			if !headerActions[field] {
				continue
			}
			re, err := regexp.Compile(f[0])
			if err != nil {
				break
			}
			rule := headerRule{pattern: re, action: field}
			if i+1 < len(f) {
				rule.header = f[i+1]
			}
			if i+2 < len(f) {
				rule.value = f[i+2]
			}
			e.headerRules = append(e.headerRules, rule)
			break
		}
	}
	for _, line := range r.BodyRewrite {
		f := splitFields(line)
		if len(f) < 2 || strings.HasPrefix(f[0], "http-") {
			e.unsupported++
			continue
		}
		re, err := regexp.Compile(f[0])
		if err != nil {
			continue
		}
		rule := bodyRule{pattern: re, action: f[1]}
		if len(f) > 2 {
			rule.from = f[2]
		}
		if len(f) > 3 {
			rule.to = f[3]
		}
		e.bodyRules = append(e.bodyRules, rule)
	}
	e.unsupported += len(r.MapLocal) + len(r.RequestBodyMock) + len(r.Script)
	return e
}

// ShouldDecrypt applies the hostname list: exclusions win, an empty list means
// every TLS connection the tunnel sees.
func (e *Engine) ShouldDecrypt(host string) bool {
	if len(e.hosts) == 0 {
		return true
	}
	allowed := false
	for _, m := range e.hosts {
		if m.negate {
			if !m.matches(host) {
				return false
			}
		} else if m.matches(host) {
			allowed = true
		}
	}
	return allowed
}

func (e *Engine) RewriteURL(rawURL string) (string, string, int, bool) {
	for _, rule := range e.urlRules {
		if !rule.pattern.MatchString(rawURL) {
			continue
		}
		switch {
		case strings.HasPrefix(rule.action, "reject"):
			return rawURL, rule.action, 0, true
		case rule.status != 0:
			target := rule.replacement
			if target == "-" || target == "_" {
				target = rawURL
			}
			return target, "redirect", rule.status, true
		case rule.replacement != "-" && rule.replacement != "_":
			return rule.replacement, "rewrite", 0, true
		}
	}
	return rawURL, "", 0, false
}

func (e *Engine) RewriteRequestHeaders(rawURL string, h map[string][]string) []string {
	return e.applyHeaders(rawURL, "request", h)
}

func (e *Engine) RewriteResponseHeaders(rawURL string, h map[string][]string) []string {
	return e.applyHeaders(rawURL, "response", h)
}

func (e *Engine) applyHeaders(rawURL, phase string, h map[string][]string) []string {
	var kinds []string
	for _, rule := range e.headerRules {
		if !rule.pattern.MatchString(rawURL) || !strings.HasPrefix(rule.action, phase) {
			continue
		}
		key := nethttpCanonical(rule.header)
		switch {
		case strings.HasSuffix(rule.action, "-del"):
			delete(h, key)
		case strings.HasSuffix(rule.action, "-add"):
			h[key] = append(h[key], rule.value)
		case strings.HasSuffix(rule.action, "-replace"):
			h[key] = []string{rule.value}
		}
		kinds = append(kinds, rule.action)
	}
	return kinds
}

func (e *Engine) RewriteResponseBody(rawURL string, body []byte) ([]byte, []string) {
	var kinds []string
	for _, rule := range e.bodyRules {
		if !strings.HasPrefix(rule.action, "response") || !rule.pattern.MatchString(rawURL) {
			continue
		}
		body = []byte(strings.ReplaceAll(string(body), rule.from, rule.to))
		kinds = append(kinds, rule.action)
	}
	return body, kinds
}

func (e *Engine) Unsupported() int { return e.unsupported }

// nethttpCanonical avoids importing net/http just for header casing; the proxy
// normalises through http.Header before calling these helpers.
func nethttpCanonical(key string) string {
	parts := strings.Split(key, "-")
	for i, part := range parts {
		if part == "" {
			continue
		}
		parts[i] = strings.ToUpper(part[:1]) + strings.ToLower(part[1:])
	}
	return strings.Join(parts, "-")
}
