package mitm

import (
	"encoding/base64"
	"net/http"
	"sort"
	"sync"
	"time"
)

const (
	defaultCaptureEntries = 512
	maxBodyBytes          = 1 << 20
)

type Action struct {
	Kind   string `json:"kind"`
	Phase  string `json:"phase"`
	Detail string `json:"detail"`
	Module string `json:"module"`
}

type Route struct {
	Rule        string   `json:"rule"`
	RulePayload string   `json:"rule-payload"`
	Chains      []string `json:"chains"`
}

type App struct {
	Process     string `json:"process"`
	ProcessPath string `json:"process-path"`
	UID         *int   `json:"uid,omitempty"`
}

// Summary is one row of the HTTP request list.
type Summary struct {
	ID           int       `json:"id"`
	Start        time.Time `json:"start"`
	Pending      bool      `json:"pending"`
	Duration     int       `json:"duration"`
	Method       string    `json:"method"`
	URL          string    `json:"url"`
	Status       int       `json:"status"`
	RequestSize  int       `json:"request-size"`
	ResponseSize int       `json:"response-size"`
	Error        string    `json:"error"`
	Host         string    `json:"host"`
	Path         string    `json:"path"`
	ContentType  string    `json:"content-type"`
	StatusClass  string    `json:"status-class"`
	Kind         string    `json:"kind"`
	Rewritten    bool      `json:"rewritten"`
	ActionKinds  []string  `json:"action-kinds"`
	Answer       string    `json:"answer"`
	ConnectionID string    `json:"connection-id,omitempty"`
	App          *App      `json:"app,omitempty"`
}

// Exchange is the full detail behind one Summary.
type Exchange struct {
	ID              int                 `json:"id"`
	Start           time.Time           `json:"start"`
	Pending         bool                `json:"pending"`
	Duration        int                 `json:"duration"`
	TTFB            int                 `json:"ttfb"`
	Method          string              `json:"method"`
	URL             string              `json:"url"`
	OriginalURL     string              `json:"original-url"`
	Proto           string              `json:"proto"`
	Status          int                 `json:"status"`
	Reason          string              `json:"reason"`
	RequestSize     int                 `json:"request-size"`
	ResponseSize    int                 `json:"response-size"`
	Error           string              `json:"error"`
	Connection      string              `json:"connection"`
	RequestHeader   map[string][]string `json:"request-header"`
	ResponseHeader  map[string][]string `json:"response-header"`
	ResponseTrailer map[string][]string `json:"response-trailer,omitempty"`
	Actions         []Action            `json:"actions"`
	Route           *Route              `json:"route,omitempty"`
	AppInfo         *App                `json:"app,omitempty"`

	// revision is the Store version at the exchange's last change. It is the
	// cursor the request list sends back as `since`: a poll must hear about an
	// exchange completed after the last page even when its id is smaller than
	// the version counter.
	revision     int
	requestBody  []byte
	responseBody []byte
}

func (x *Exchange) summary() Summary {
	class := ""
	if x.Status >= 100 && x.Status < 600 {
		class = string(rune('0'+x.Status/100)) + "xx"
	}
	contentType := firstHeader(x.ResponseHeader, "Content-Type")
	answer := ""
	for _, a := range x.Actions {
		if a.Kind == "reject" || a.Kind == "redirect" || a.Kind == "map-local" || a.Kind == "script" {
			answer = a.Kind
			break
		}
	}
	actionKinds := make([]string, 0, len(x.Actions))
	for _, a := range x.Actions {
		actionKinds = append(actionKinds, a.Kind)
	}
	return Summary{
		ID:           x.ID,
		Start:        x.Start,
		Pending:      x.Pending,
		Duration:     x.Duration,
		Method:       x.Method,
		URL:          x.URL,
		Status:       x.Status,
		RequestSize:  x.RequestSize,
		ResponseSize: x.ResponseSize,
		Error:        x.Error,
		Host:         hostOf(x.URL),
		Path:         pathOf(x.URL),
		ContentType:  contentType,
		StatusClass:  class,
		Kind:         contentType,
		Rewritten:    len(x.Actions) > 0,
		ActionKinds:  actionKinds,
		Answer:       answer,
		ConnectionID: x.Connection,
		App:          x.AppInfo,
	}
}

func firstHeader(h map[string][]string, key string) string {
	if values, ok := h[http.CanonicalHeaderKey(key)]; ok && len(values) > 0 {
		return values[0]
	}
	return ""
}

type QueryPage struct {
	Capturing bool       `json:"capturing"`
	Since     *time.Time `json:"since,omitempty"`
	Version   int        `json:"version"`
	Oldest    int        `json:"oldest"`
	Held      int        `json:"held"`
	Matched   int        `json:"matched"`
	Exchanges []Summary  `json:"exchanges"`
	Next      *int       `json:"next,omitempty"`
	Unmatched []int      `json:"unmatched"`
}

type ExchangeList struct {
	Capturing bool       `json:"capturing"`
	Since     *time.Time `json:"since,omitempty"`
	Exchanges []Summary  `json:"exchanges"`
	Closed    bool       `json:"closed"`
}

type Body struct {
	Data      string `json:"data"`
	Truncated bool   `json:"truncated"`
	Encoding  string `json:"encoding"`
}

type ScriptOutput struct {
	Logs   []string `json:"logs"`
	Result string   `json:"result"`
	Error  string   `json:"error"`
}

// Store keeps the most recent exchanges in memory. It is bounded so a busy
// connection cannot grow the Core without limit.
type Store struct {
	mu      sync.RWMutex
	capture bool
	since   time.Time
	version int
	nextID  int
	limit   int
	entries map[int]*Exchange
	order   []int
}

func NewStore() *Store {
	return &Store{limit: defaultCaptureEntries, entries: map[int]*Exchange{}}
}

func (s *Store) SetCapture(on bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if on && !s.capture {
		s.entries = map[int]*Exchange{}
		s.order = nil
		s.since = time.Now().UTC()
	}
	s.capture = on
	s.version++
}

func (s *Store) Capturing() bool {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.capture
}

func (s *Store) Add(x *Exchange) int {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.capture {
		return 0
	}
	s.nextID++
	x.ID = s.nextID
	x.Start = time.Now().UTC()
	x.Pending = true
	if x.RequestHeader == nil {
		x.RequestHeader = map[string][]string{}
	}
	if x.ResponseHeader == nil {
		x.ResponseHeader = map[string][]string{}
	}
	if x.ResponseTrailer == nil {
		x.ResponseTrailer = map[string][]string{}
	}
	s.version++
	x.revision = s.version
	s.entries[x.ID] = x
	s.order = append(s.order, x.ID)
	for len(s.order) > s.limit {
		delete(s.entries, s.order[0])
		s.order = s.order[1:]
	}
	return x.ID
}

func (s *Store) Complete(id int, finish func(*Exchange)) {
	if id == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	x := s.entries[id]
	if x == nil {
		return
	}
	finish(x)
	x.Pending = false
	x.Duration = int(time.Since(x.Start).Milliseconds())
	s.version++
	x.revision = s.version
}

func (s *Store) Get(id int) *Exchange {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.entries[id]
}

func (s *Store) Query(before, since *int, limit int) QueryPage {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if limit <= 0 {
		limit = 64
	}
	page := QueryPage{
		Capturing: s.capture,
		Since:     timePointer(s.since),
		Version:   s.version,
		Held:      len(s.order),
		Unmatched: []int{},
		Exchanges: []Summary{},
	}
	if len(s.order) > 0 {
		page.Oldest = s.order[0]
	}
	upper := len(s.order)
	if before != nil {
		upper = sort.Search(len(s.order), func(i int) bool { return s.order[i] >= *before })
	}
	// `since` is a Store version, not an id: an exchange edited after the last
	// page must be sent again even when its id is lower than that version.
	ids := make([]int, 0, upper)
	for _, id := range s.order[:upper] {
		x := s.entries[id]
		if x != nil && (since == nil || x.revision > *since) {
			ids = append(ids, id)
		}
	}
	for i := len(ids) - 1; i >= 0 && len(page.Exchanges) < limit; i-- {
		if x := s.entries[ids[i]]; x != nil {
			page.Exchanges = append(page.Exchanges, x.summary())
		}
	}
	page.Matched = len(ids)
	if len(page.Exchanges) < len(ids) && len(page.Exchanges) > 0 {
		next := page.Exchanges[len(page.Exchanges)-1].ID
		page.Next = &next
	}
	return page
}

func timePointer(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (s *Store) ForConnection(id string) ExchangeList {
	s.mu.RLock()
	defer s.mu.RUnlock()
	list := ExchangeList{Capturing: s.capture, Since: timePointer(s.since), Exchanges: []Summary{}}
	if id == "" {
		return list
	}
	for i := len(s.order) - 1; i >= 0; i-- {
		x := s.entries[s.order[i]]
		if x != nil && x.Connection == id {
			list.Exchanges = append(list.Exchanges, x.summary())
		}
	}
	return list
}

func (s *Store) Body(id int, response bool) *Body {
	s.mu.RLock()
	defer s.mu.RUnlock()
	x := s.entries[id]
	if x == nil {
		return nil
	}
	data := x.requestBody
	encoding := firstHeader(x.RequestHeader, "Content-Encoding")
	if response {
		data = x.responseBody
		encoding = firstHeader(x.ResponseHeader, "Content-Encoding")
	}
	return &Body{
		Data:      base64.StdEncoding.EncodeToString(data),
		Truncated: len(data) >= maxBodyBytes,
		Encoding:  encoding,
	}
}

func (s *Store) PutBody(id int, response bool, data []byte) {
	if id == 0 {
		return
	}
	if len(data) > maxBodyBytes {
		data = data[:maxBodyBytes]
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if x := s.entries[id]; x != nil {
		if response {
			x.responseBody = data
		} else {
			x.requestBody = data
		}
	}
}

func hostOf(rawURL string) string {
	rest := rawURL
	if i := indexOf(rest, "://"); i >= 0 {
		rest = rest[i+3:]
	}
	if i := indexOf(rest, "/"); i >= 0 {
		rest = rest[:i]
	}
	if i := indexOf(rest, "@"); i >= 0 {
		rest = rest[i+1:]
	}
	return rest
}

func pathOf(rawURL string) string {
	i := indexOf(rawURL, "://")
	if i < 0 {
		return rawURL
	}
	rest := rawURL[i+3:]
	j := indexOf(rest, "/")
	if j < 0 {
		return "/"
	}
	return rest[j:]
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
