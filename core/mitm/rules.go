package mitm

import (
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/dlclark/regexp2"
	"github.com/itchyny/gojq"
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

// regexMatchTimeout bounds one regexp2 evaluation so a hostile or careless
// pattern cannot stall the request path. regexp2 is .NET-flavoured, not an
// ECMAScript engine; patterns using features it lacks are rejected at
// compile time and reported as diagnostics instead of being approximated.
const regexMatchTimeout = 200 * time.Millisecond

// RawBodyLimit bounds the compressed bytes one exchange buffers for body
// actions, DecodedBodyLimit the bytes after content decoding. Both are the
// pre-benchmark initial values from the design, not confirmed requirements.
const (
	RawBodyLimit     = 1 << 20
	DecodedBodyLimit = 1 << 20
)

func compilePattern(expr string) (*regexp2.Regexp, error) {
	re, err := regexp2.Compile(expr, regexp2.None)
	if err != nil {
		return nil, err
	}
	re.MatchTimeout = regexMatchTimeout
	return re, nil
}

func matchURL(re *regexp2.Regexp, rawURL string) bool {
	matched, err := re.MatchString(rawURL)
	return err == nil && matched
}

var (
	rejectNames = map[string]bool{
		"reject": true, "reject-200": true, "reject-img": true,
		"reject-dict": true, "reject-array": true,
	}
	urlActions = map[string]bool{
		"302": true, "307": true, "header": true, "url-and-header": true,
		"transparent": true, "url": true, "-": true,
	}
	headerActions = map[string]bool{
		"header-add": true, "header-del": true, "header-replace": true,
		"header-replace-regex": true, "header-text-replace": true,
	}
)

// Validate checks every line the host sends through mitm.validate. Lines whose
// action this core cannot execute are still accepted: the host shows only real
// syntax errors, and the engine reports unsupported actions as diagnostics.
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
		if _, err := regexp2.Compile(fields[0], regexp2.None); err != nil {
			return "invalid URL pattern: " + err.Error()
		}
		switch len(fields) {
		case 1:
			return "expected a pattern and a replacement or action"
		case 2:
			// pattern replacement, or pattern reject.
		default:
			action := fields[len(fields)-1]
			if !urlActions[action] && !rejectNames[action] {
				return "unknown action " + action
			}
		}
	case "header-rewrite":
		if len(fields) < 3 {
			return "expected a phase, a pattern and a header action"
		}
		if fields[0] != "http-request" && fields[0] != "http-response" {
			return "unknown phase " + fields[0]
		}
		if _, err := regexp2.Compile(fields[1], regexp2.None); err != nil {
			return "invalid URL pattern: " + err.Error()
		}
		if !headerActions[fields[2]] {
			return "unknown header action " + fields[2]
		}
	case "body-rewrite":
		if len(fields) < 2 {
			return "expected a phase and a pattern"
		}
		phase := fields[0]
		if phase != "http-request" && phase != "http-response" &&
			phase != "http-request-jq" && phase != "http-response-jq" {
			return "unknown phase " + phase
		}
		if _, err := regexp2.Compile(fields[1], regexp2.None); err != nil {
			return "invalid URL pattern: " + err.Error()
		}
	case "map-local", "request-body-mock":
		if _, err := regexp2.Compile(fields[0], regexp2.None); err != nil {
			return "invalid URL pattern: " + err.Error()
		}
	case "script":
		if !strings.Contains(line, "=") {
			return "expected a script name and its parameters"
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
	pattern *regexp2.Regexp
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
	re, err := compilePattern("(?i)^" + quoted + "$")
	if err != nil {
		return hostMatch{}, err
	}
	return hostMatch{negate: negate, pattern: re}, nil
}

func (m hostMatch) matches(host string) bool {
	host = strings.ToLower(host)
	hit := false
	if m.pattern != nil {
		hit = matchURL(m.pattern, host)
	} else {
		hit = host == m.literal || strings.HasSuffix(host, "."+m.literal)
	}
	return hit != m.negate
}

// Phase is one pipeline stage; rule type, not the matched URL, decides it.
type Phase int

const (
	PhaseRequestHeader Phase = iota
	PhaseRequestURL
	PhaseRequestBody
	PhaseResponseHeader
	PhaseResponseBody
)

func (p Phase) String() string {
	switch p {
	case PhaseRequestHeader:
		return "request-header"
	case PhaseRequestURL:
		return "request-url"
	case PhaseRequestBody:
		return "request-body"
	case PhaseResponseHeader:
		return "response-header"
	case PhaseResponseBody:
		return "response-body"
	}
	return "unknown"
}

// ActionType is the structured action of one compiled rule.
type ActionType int

const (
	ActionHeaderAdd ActionType = iota
	ActionHeaderDel
	ActionHeaderReplace
	ActionHeaderReplaceRegex
	ActionURLReplace
	ActionRedirect
	// ActionReject terminates the request without synthesising a response.
	ActionReject
	// ActionReject200 is the FlClash extension: a local HTTP 200 with an
	// empty body. It is not Surge syntax and never pretends to be.
	ActionReject200
	ActionBodyReplaceRegex
	ActionJQ
)

func (a ActionType) String() string {
	switch a {
	case ActionHeaderAdd:
		return "header-add"
	case ActionHeaderDel:
		return "header-del"
	case ActionHeaderReplace:
		return "header-replace"
	case ActionHeaderReplaceRegex:
		return "header-replace-regex"
	case ActionURLReplace:
		return "url-replace"
	case ActionRedirect:
		return "redirect"
	case ActionReject:
		return "reject"
	case ActionReject200:
		return "reject-200"
	case ActionBodyReplaceRegex:
		return "body-replace-regex"
	case ActionJQ:
		return "jq"
	}
	return "unknown"
}

// Rule is one immutable compiled rule. Every rule matches the original URL
// of the exchange, so a stage's edits never change what later stages match.
type Rule struct {
	Order  int
	List   string
	Index  int
	Phase  Phase
	Action ActionType
	Match  *regexp2.Regexp
	Header string
	Value  string
	From   *regexp2.Regexp
	To     string
	Status int
	JQ     *gojq.Code
}

// Diagnostic is one line the engine will not execute, with the reason.
type Diagnostic struct {
	List   string `json:"list"`
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

// Engine is the compiled, immutable Surge-subset snapshot of the rules this
// core executes. It is built once per configuration load and shared by every
// exchange; nothing on the request path mutates it.
type Engine struct {
	hosts          []hostMatch
	requestHeader  []Rule
	url            []Rule
	requestBody    []Rule
	responseHeader []Rule
	responseBody   []Rule
	diagnostics    []Diagnostic
}

// Compile parses the Surge-subset lines into the structured snapshot. Lines
// outside the subset become diagnostics and never execute.
func Compile(r Rules) *Engine {
	e := &Engine{}
	order := 0
	next := func() int {
		order++
		return order
	}
	for i, line := range r.Hostname {
		if strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		m, err := hostMatcher(line)
		if err != nil {
			e.diagnostics = append(e.diagnostics, Diagnostic{List: "hostname", Index: i, Reason: err.Error()})
			continue
		}
		e.hosts = append(e.hosts, m)
	}
	for i, line := range r.URLRewrite {
		rule, reason := compileURLRule(line, next)
		if reason != "" {
			e.diagnostics = append(e.diagnostics, Diagnostic{List: "url-rewrite", Index: i, Reason: reason})
			continue
		}
		rule.List = "url-rewrite"
		rule.Index = i
		e.url = append(e.url, rule)
	}
	for i, line := range r.HeaderRewrite {
		rule, reason := compileHeaderRule(line, next)
		if reason != "" {
			e.diagnostics = append(e.diagnostics, Diagnostic{List: "header-rewrite", Index: i, Reason: reason})
			continue
		}
		rule.List = "header-rewrite"
		rule.Index = i
		if rule.Phase == PhaseRequestHeader {
			e.requestHeader = append(e.requestHeader, rule)
		} else {
			e.responseHeader = append(e.responseHeader, rule)
		}
	}
	for i, line := range r.BodyRewrite {
		rule, reason := compileBodyRule(line, next)
		if reason != "" {
			e.diagnostics = append(e.diagnostics, Diagnostic{List: "body-rewrite", Index: i, Reason: reason})
			continue
		}
		rule.List = "body-rewrite"
		rule.Index = i
		if rule.Phase == PhaseRequestBody {
			e.requestBody = append(e.requestBody, rule)
		} else {
			e.responseBody = append(e.responseBody, rule)
		}
	}
	for i := range r.MapLocal {
		e.diagnostics = append(e.diagnostics, Diagnostic{List: "map-local", Index: i, Reason: "map-local is not supported"})
	}
	for i := range r.RequestBodyMock {
		e.diagnostics = append(e.diagnostics, Diagnostic{List: "request-body-mock", Index: i, Reason: "request-body-mock is not supported"})
	}
	return e
}

// compileURLRule reads `pattern replacement [type]` or `pattern reject[-200]`.
func compileURLRule(line string, next func() int) (Rule, string) {
	fields := splitFields(line)
	if len(fields) < 2 {
		return Rule{}, "expected a pattern and a replacement or action"
	}
	rule := Rule{Order: next(), Phase: PhaseRequestURL}
	last := fields[len(fields)-1]
	if rejectNames[last] {
		switch last {
		case "reject":
			rule.Action = ActionReject
		case "reject-200":
			rule.Action = ActionReject200
		default:
			return Rule{}, "reject form " + last + " is not supported"
		}
	} else if isStatus(last) || last == "header" {
		if len(fields) < 3 {
			return Rule{}, "expected a redirect target"
		}
		if isStatus(last) {
			rule.Action = ActionRedirect
			rule.Status, _ = strconv.Atoi(last)
			if rule.Status != 302 && rule.Status != 307 {
				return Rule{}, "only 302 and 307 redirects are supported"
			}
		} else {
			rule.Action = ActionURLReplace
		}
		rule.Value = fields[len(fields)-2]
	} else if len(fields) == 2 {
		rule.Action = ActionURLReplace
		rule.Value = fields[1]
	} else {
		return Rule{}, "unknown action " + last
	}
	if rule.Value == "-" || rule.Value == "_" {
		rule.Value = ""
	}
	re, err := compilePattern(fields[0])
	if err != nil {
		return Rule{}, "invalid URL pattern: " + err.Error()
	}
	rule.Match = re
	return rule, ""
}

// compileHeaderRule reads `phase pattern header-(add|del|replace|replace-regex) name [value]`.
func compileHeaderRule(line string, next func() int) (Rule, string) {
	fields := splitFields(line)
	if len(fields) < 3 {
		return Rule{}, "expected a phase, a pattern and a header action"
	}
	rule := Rule{Order: next()}
	switch fields[0] {
	case "http-request":
		rule.Phase = PhaseRequestHeader
	case "http-response":
		rule.Phase = PhaseResponseHeader
	default:
		return Rule{}, "unknown phase " + fields[0]
	}
	switch fields[2] {
	case "header-add":
		rule.Action = ActionHeaderAdd
	case "header-del":
		rule.Action = ActionHeaderDel
	case "header-replace":
		rule.Action = ActionHeaderReplace
	case "header-replace-regex":
		rule.Action = ActionHeaderReplaceRegex
	default:
		return Rule{}, "header action " + fields[2] + " is not supported"
	}
	if len(fields) > 3 {
		rule.Header = fields[3]
	}
	if rule.Header == "" && rule.Action != ActionHeaderReplaceRegex {
		return Rule{}, "missing a header name"
	}
	if len(fields) > 4 {
		rule.Value = fields[4]
	}
	if rule.Action == ActionHeaderReplaceRegex {
		if len(fields) < 5 {
			return Rule{}, "header-replace-regex expects name, pattern and value"
		}
		re, err := compilePattern(fields[4])
		if err != nil {
			return Rule{}, "invalid header pattern: " + err.Error()
		}
		rule.From = re
		if len(fields) > 5 {
			rule.To = fields[5]
		}
	}
	re, err := compilePattern(fields[1])
	if err != nil {
		return Rule{}, "invalid URL pattern: " + err.Error()
	}
	rule.Match = re
	return rule, ""
}

// compileBodyRule reads `phase pattern from to` or `phase-jq pattern expr`.
func compileBodyRule(line string, next func() int) (Rule, string) {
	fields := splitFields(line)
	if len(fields) < 2 {
		return Rule{}, "expected a phase and a pattern"
	}
	rule := Rule{Order: next()}
	jq := false
	switch fields[0] {
	case "http-request":
		rule.Phase = PhaseRequestBody
	case "http-response":
		rule.Phase = PhaseResponseBody
	case "http-request-jq":
		rule.Phase, jq = PhaseRequestBody, true
	case "http-response-jq":
		rule.Phase, jq = PhaseResponseBody, true
	default:
		return Rule{}, "unknown phase " + fields[0]
	}
	if jq {
		rule.Action = ActionJQ
		rule.Value = strings.Join(fields[2:], " ")
		if rule.Value == "" {
			return Rule{}, "missing a jq expression"
		}
		code, err := compileJQ(rule.Value)
		if err != nil {
			return Rule{}, "invalid jq expression: " + err.Error()
		}
		rule.JQ = code
	} else {
		if len(fields) < 4 {
			return Rule{}, "expected a pattern, a match expression and a replacement"
		}
		rule.Action = ActionBodyReplaceRegex
		re, err := compilePattern(fields[2])
		if err != nil {
			return Rule{}, "invalid body pattern: " + err.Error()
		}
		rule.From = re
		rule.To = fields[3]
	}
	re, err := compilePattern(fields[1])
	if err != nil {
		return Rule{}, "invalid URL pattern: " + err.Error()
	}
	rule.Match = re
	return rule, ""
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

// Diagnostics lists every line the snapshot will not execute and why.
func (e *Engine) Diagnostics() []Diagnostic {
	return e.diagnostics
}

// URLAction is what the URL stage decided for one exchange.
type URLAction int

const (
	URLNone URLAction = iota
	URLReplace
	URLRedirect
	URLReject
	URLReject200
)

// URLDecision is the outcome of the URL stage.
type URLDecision struct {
	Action URLAction
	Target string
	Status int
	Rule   *Rule
}

// DecideURL applies the URL conflict model: the first terminating action
// short-circuits, otherwise the first rule producing a valid replacement
// wins and later URL rules never chain onto its result.
func (e *Engine) DecideURL(rawURL string) URLDecision {
	for i := range e.url {
		rule := &e.url[i]
		if !matchURL(rule.Match, rawURL) {
			continue
		}
		switch rule.Action {
		case ActionReject:
			return URLDecision{Action: URLReject, Rule: rule}
		case ActionReject200:
			return URLDecision{Action: URLReject200, Rule: rule}
		case ActionRedirect:
			target, err := rule.Match.Replace(rawURL, rule.Value, -1, -1)
			if err != nil || !validRedirectTarget(target) {
				continue
			}
			return URLDecision{Action: URLRedirect, Target: target, Status: rule.Status, Rule: rule}
		case ActionURLReplace:
			target, err := rule.Match.Replace(rawURL, rule.Value, -1, -1)
			if err != nil || !validRewriteTarget(target) {
				continue
			}
			return URLDecision{Action: URLReplace, Target: target, Rule: rule}
		}
	}
	return URLDecision{}
}

func validRedirectTarget(target string) bool {
	if strings.ContainsAny(target, "\r\n") {
		return false
	}
	return strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")
}

// validRewriteTarget accepts absolute URLs and path-only replacements that
// keep the exchange on its original origin.
func validRewriteTarget(target string) bool {
	if target == "" || strings.ContainsAny(target, "\r\n") {
		return false
	}
	if strings.HasPrefix(target, "/") {
		return !strings.HasPrefix(target, "//")
	}
	return strings.HasPrefix(target, "http://") || strings.HasPrefix(target, "https://")
}

// ApplyRequestHeaders runs every matching request-header rule in order; each
// one reads the result of the rules before it.
func (e *Engine) ApplyRequestHeaders(rawURL string, h map[string][]string) []string {
	return applyHeaderRules(e.requestHeader, rawURL, h)
}

// ApplyResponseHeaders runs every matching response-header rule in order.
func (e *Engine) ApplyResponseHeaders(rawURL string, h map[string][]string) []string {
	return applyHeaderRules(e.responseHeader, rawURL, h)
}

func applyHeaderRules(rules []Rule, rawURL string, h map[string][]string) []string {
	var applied []string
	for i := range rules {
		rule := &rules[i]
		if !matchURL(rule.Match, rawURL) {
			continue
		}
		key := nethttpCanonical(rule.Header)
		switch rule.Action {
		case ActionHeaderAdd:
			h[key] = append(h[key], rule.Value)
		case ActionHeaderDel:
			delete(h, key)
		case ActionHeaderReplace:
			h[key] = []string{rule.Value}
		case ActionHeaderReplaceRegex:
			values, ok := h[key]
			if !ok {
				continue
			}
			for j, value := range values {
				replaced, err := rule.From.Replace(value, rule.To, -1, -1)
				if err != nil {
					continue
				}
				values[j] = replaced
			}
		}
		applied = append(applied, rule.Action.String())
	}
	return applied
}

// ApplyRequestBody runs the request body rules in order. A failing rule
// rolls back only itself: earlier successful rules stay applied.
func (e *Engine) ApplyRequestBody(rawURL string, body []byte) ([]byte, []string) {
	return applyBodyRules(e.requestBody, rawURL, body)
}

// ApplyResponseBody runs the response body rules in order.
func (e *Engine) ApplyResponseBody(rawURL string, body []byte) ([]byte, []string) {
	return applyBodyRules(e.responseBody, rawURL, body)
}

func applyBodyRules(rules []Rule, rawURL string, body []byte) ([]byte, []string) {
	var applied []string
	for i := range rules {
		rule := &rules[i]
		if !matchURL(rule.Match, rawURL) {
			continue
		}
		if rule.Action == ActionJQ {
			next, ok, err := ApplyJQ(rule, body)
			if err != nil || !ok {
				continue
			}
			body = next
			applied = append(applied, rule.Action.String())
			continue
		}
		next, err := rule.From.Replace(string(body), rule.To, -1, -1)
		if err != nil {
			continue
		}
		body = []byte(next)
		applied = append(applied, rule.Action.String())
	}
	return body, applied
}

// HasRequestBodyRules reports whether any request body rule may match, the
// cheap check that lets an exchange keep its body streaming.
func (e *Engine) HasRequestBodyRules() bool { return len(e.requestBody) > 0 }

// HasResponseBodyRules reports the same for the response phase.
func (e *Engine) HasResponseBodyRules() bool { return len(e.responseBody) > 0 }

// MayRewriteRequestBody reports whether any request body rule matches the
// URL; only then does the exchange buffer the request body at all.
func (e *Engine) MayRewriteRequestBody(rawURL string) bool {
	return anyRuleMatches(e.requestBody, rawURL)
}

// MayRewriteResponseBody reports the same for the response phase.
func (e *Engine) MayRewriteResponseBody(rawURL string) bool {
	return anyRuleMatches(e.responseBody, rawURL)
}

func anyRuleMatches(rules []Rule, rawURL string) bool {
	for i := range rules {
		if matchURL(rules[i].Match, rawURL) {
			return true
		}
	}
	return false
}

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
