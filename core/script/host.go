package script

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"
	"unicode/utf8"

	"core/script/quickjs"
)

// hostDone implements $done: exactly one call commits the result, a second
// call invalidates it, and a malformed payload fails the run.
func (s *Session) hostDone(js *quickjs.Context, _ quickjs.Value, args []quickjs.Value) (quickjs.Value, error) {
	if s.doneCalled {
		s.invalid = true
		return quickjs.Value{}, errors.New("$done called more than once")
	}
	s.doneCalled = true
	if len(args) == 0 || args[0].IsUndefined() || args[0].IsNull() {
		return js.Undefined(), nil
	}
	if !args[0].IsObject() || args[0].IsArray() || args[0].IsFunction() {
		s.invalid = true
		return quickjs.Value{}, errors.New("$done expects an object")
	}
	if err := s.parseResult(args[0]); err != nil {
		s.invalid = true
		return quickjs.Value{}, err
	}
	return js.Undefined(), nil
}

func (s *Session) parseResult(obj quickjs.Value) error {
	switch s.cfg.Trigger {
	case TriggerHTTPRequest:
		return s.parseRequestResult(obj)
	case TriggerHTTPResponse:
		return s.parseResponseResult(obj)
	case TriggerGeneric, TriggerManual:
		title := obj.Get("title")
		defer title.Free()
		if title.IsString() {
			s.result.Title = title.String()
		}
		content := obj.Get("content")
		defer content.Free()
		if content.IsString() {
			s.result.Content = content.String()
		}
		return nil
	default:
		// cron and event scripts must call $done but their result is ignored.
		return nil
	}
}

func (s *Session) parseRequestResult(obj quickjs.Value) error {
	if abort := obj.Get("abort"); abort.IsBool() && abort.ToBool() {
		abort.Free()
		s.result.Abort = true
		return nil
	} else {
		abort.Free()
	}
	if response := obj.Get("response"); response.IsObject() {
		defer response.Free()
		synthetic, err := parseSyntheticResponse(response)
		if err != nil {
			return err
		}
		s.result.Synthetic = synthetic
		return nil
	} else {
		response.Free()
	}
	if v := obj.Get("url"); v.IsString() {
		defer v.Free()
		raw := v.String()
		if err := validateURL(raw); err != nil {
			return fmt.Errorf("invalid url: %w", err)
		}
		s.result.URL = &raw
	} else {
		v.Free()
	}
	if v := obj.Get("method"); v.IsString() {
		defer v.Free()
		method := strings.ToUpper(v.String())
		if !validHeaderName(method) {
			return errors.New("invalid method")
		}
		s.result.Method = &method
	} else {
		v.Free()
	}
	if v := obj.Get("headers"); v.IsObject() {
		defer v.Free()
		headers, err := jsHeadersToGo(v)
		if err != nil {
			return err
		}
		s.result.Headers = headers
	} else {
		v.Free()
	}
	body, has, err := jsBodyToGo(obj.Get("body"))
	if err != nil {
		return err
	}
	if has {
		s.result.Body = body
	}
	return nil
}

func (s *Session) parseResponseResult(obj quickjs.Value) error {
	if v := obj.Get("status"); v.IsNumber() {
		defer v.Free()
		status := int(v.ToInt64())
		if status < 200 || status > 599 {
			return fmt.Errorf("invalid status %d", status)
		}
		s.result.Status = &status
	} else {
		v.Free()
	}
	if v := obj.Get("headers"); v.IsObject() {
		defer v.Free()
		headers, err := jsHeadersToGo(v)
		if err != nil {
			return err
		}
		s.result.Headers = headers
	} else {
		v.Free()
	}
	body, has, err := jsBodyToGo(obj.Get("body"))
	if err != nil {
		return err
	}
	if has {
		s.result.Body = body
	}
	return nil
}

func parseSyntheticResponse(obj quickjs.Value) (*SyntheticResponse, error) {
	out := &SyntheticResponse{Status: 200}
	if v := obj.Get("status"); v.IsNumber() {
		defer v.Free()
		status := int(v.ToInt64())
		if status < 200 || status > 599 {
			return nil, fmt.Errorf("invalid synthetic status %d", status)
		}
		out.Status = status
	} else {
		v.Free()
	}
	if v := obj.Get("headers"); v.IsObject() {
		defer v.Free()
		headers, err := jsHeadersToGo(v)
		if err != nil {
			return nil, err
		}
		out.Headers = headers
	} else {
		v.Free()
	}
	body, has, err := jsBodyToGo(obj.Get("body"))
	if err != nil {
		return nil, err
	}
	if has {
		out.Body = body
	}
	return out, nil
}

// jsHeadersToGo reads both Surge header forms: the plain object (string or
// string array per field) and the ordered [{field, value}, ...] array.
func jsHeadersToGo(v quickjs.Value) (map[string][]string, error) {
	out := map[string][]string{}
	if v.IsArray() {
		length := v.Length()
		if length > 256 {
			return nil, errors.New("too many headers")
		}
		for i := 0; i < length; i++ {
			entry := v.GetIndex(i)
			field := entry.Get("field")
			value := entry.Get("value")
			name, val := field.String(), value.String()
			field.Free()
			value.Free()
			entry.Free()
			if !validHeaderName(name) || !validHeaderValue(val) {
				return nil, fmt.Errorf("invalid header %q", name)
			}
			out[name] = append(out[name], val)
		}
		return out, nil
	}
	keys, err := v.Keys()
	if err != nil {
		return nil, err
	}
	if len(keys) > 256 {
		return nil, errors.New("too many headers")
	}
	for _, key := range keys {
		if !validHeaderName(key) {
			return nil, fmt.Errorf("invalid header %q", key)
		}
		value := v.Get(key)
		switch {
		case value.IsString():
			if !validHeaderValue(value.String()) {
				value.Free()
				return nil, fmt.Errorf("invalid value for header %q", key)
			}
			out[key] = []string{value.String()}
		case value.IsArray():
			length := value.Length()
			if length > 64 {
				value.Free()
				return nil, fmt.Errorf("too many values for header %q", key)
			}
			for i := 0; i < length; i++ {
				item := value.GetIndex(i)
				if !item.IsString() || !validHeaderValue(item.String()) {
					item.Free()
					value.Free()
					return nil, fmt.Errorf("invalid value for header %q", key)
				}
				out[key] = append(out[key], item.String())
				item.Free()
			}
		default:
			value.Free()
			return nil, fmt.Errorf("invalid value for header %q", key)
		}
		value.Free()
	}
	return out, nil
}

// jsBodyToGo reads a body field as UTF-8 string or Uint8Array.
func jsBodyToGo(v quickjs.Value) ([]byte, bool, error) {
	defer v.Free()
	switch {
	case v.IsUndefined() || v.IsNull():
		return nil, false, nil
	case v.IsString():
		return []byte(v.String()), true, nil
	case v.IsUint8Array() || v.IsArrayBuffer():
		data, err := v.Bytes()
		if err != nil {
			return nil, false, err
		}
		if len(data) > maxBodyBytes {
			return nil, false, errors.New("body exceeds the size limit")
		}
		return data, true, nil
	}
	return nil, false, errors.New("body must be a string or Uint8Array")
}

// hostSetTimeout implements the restricted setTimeout: bounded count, bounded
// delay, and never beyond the session deadline.
func (s *Session) hostSetTimeout(js *quickjs.Context, _ quickjs.Value, args []quickjs.Value) (quickjs.Value, error) {
	if s.doneCalled {
		return quickjs.Value{}, errors.New("setTimeout after $done")
	}
	if len(args) < 1 || !args[0].IsFunction() {
		return quickjs.Value{}, errors.New("setTimeout expects a callback")
	}
	s.mu.Lock()
	if len(s.timers) >= maxTimers {
		s.mu.Unlock()
		return quickjs.Value{}, errors.New("too many pending timers")
	}
	s.nextTimerID++
	id := s.nextTimerID
	s.mu.Unlock()

	delay := 0 * time.Millisecond
	if len(args) > 1 && args[1].IsNumber() {
		delay = time.Duration(args[1].ToFloat64() * float64(time.Millisecond))
	}
	if delay < 0 {
		delay = 0
	}
	// A timer may outlive the session deadline; the deadline interrupt then
	// fails the run before the timer would fire.
	entry := &timerEntry{id: id, callback: args[0].Dup(), fireAt: time.Now().Add(delay)}
	for _, arg := range args[2:] {
		entry.args = append(entry.args, arg.Dup())
	}
	s.mu.Lock()
	s.timers[id] = entry
	s.mu.Unlock()
	s.poke()
	return js.NewInt64(int64(id)), nil
}

func (s *Session) hostClearTimeout(js *quickjs.Context, _ quickjs.Value, args []quickjs.Value) (quickjs.Value, error) {
	if len(args) < 1 || !args[0].IsNumber() {
		return js.Undefined(), nil
	}
	id := int(args[0].ToInt64())
	s.mu.Lock()
	entry := s.timers[id]
	delete(s.timers, id)
	s.mu.Unlock()
	if entry != nil {
		entry.free()
	}
	return js.Undefined(), nil
}

// hostHTTPClient implements the Surge-style $httpClient verbs.
func (s *Session) hostHTTPClient(js *quickjs.Context, method string, args []quickjs.Value) (quickjs.Value, error) {
	if s.doneCalled {
		return quickjs.Value{}, errors.New("$httpClient after $done")
	}
	if s.cfg.Executor == nil {
		return quickjs.Value{}, errors.New("$httpClient is unavailable")
	}
	if s.subrequests >= maxSubrequests {
		return quickjs.Value{}, errors.New("too many subrequests")
	}
	if len(args) < 2 {
		return quickjs.Value{}, errors.New("$httpClient expects a request and a callback")
	}
	requestArg := args[0]
	callback := args[1]
	if !callback.IsFunction() {
		return quickjs.Value{}, errors.New("$httpClient expects a callback")
	}
	req, err := parseSubrequest(method, requestArg)
	if err != nil {
		return quickjs.Value{}, err
	}
	if req.Timeout <= 0 || req.Timeout > s.remaining() {
		req.Timeout = s.remaining()
	}
	s.subrequests++

	s.mu.Lock()
	s.nextReqID++
	id := s.nextReqID
	s.mu.Unlock()

	ctx, cancel := context.WithTimeout(s.ctx, req.Timeout)
	pending := &pendingRequest{callback: callback.Dup(), binary: req.Binary, cancel: cancel}
	s.mu.Lock()
	s.requests[id] = pending
	s.mu.Unlock()

	s.cfg.Executor.Do(ctx, req, func(res Subresult) {
		s.postHttp(httpEvent{id: id, res: res})
	})
	s.poke()
	return js.Undefined(), nil
}

func parseSubrequest(method string, v quickjs.Value) (Subrequest, error) {
	req := Subrequest{Method: method, Headers: map[string][]string{}}
	if v.IsString() {
		req.URL = v.String()
	} else if v.IsObject() {
		if u := v.Get("url"); u.IsString() {
			req.URL = u.String()
			u.Free()
		} else {
			u.Free()
		}
		if m := v.Get("method"); m.IsString() {
			req.Method = strings.ToUpper(m.String())
			m.Free()
		} else {
			m.Free()
		}
		if h := v.Get("headers"); h.IsObject() {
			headers, err := jsHeadersToGo(h)
			h.Free()
			if err != nil {
				return Subrequest{}, err
			}
			req.Headers = headers
		} else {
			h.Free()
		}
		body, has, err := jsBodyToGo(v.Get("body"))
		if err != nil {
			return Subrequest{}, err
		}
		if has {
			req.Body = body
		}
		if t := v.Get("timeout"); t.IsNumber() {
			req.Timeout = time.Duration(t.ToFloat64() * float64(time.Second))
			t.Free()
		} else {
			t.Free()
		}
		if b := v.Get("binary-mode"); b.IsBool() {
			req.Binary = b.ToBool()
			b.Free()
		} else {
			b.Free()
		}
		if r := v.Get("auto-redirect"); r.IsBool() {
			req.AutoRedirect = r.ToBool()
			r.Free()
		} else {
			r.Free()
		}
		if c := v.Get("auto-cookie"); c.IsBool() {
			req.AutoCookie = c.ToBool()
			c.Free()
		} else {
			c.Free()
		}
	} else {
		return Subrequest{}, errors.New("request must be a URL string or an object")
	}
	if err := validateURL(req.URL); err != nil {
		return Subrequest{}, err
	}
	if !validHeaderName(req.Method) {
		return Subrequest{}, errors.New("invalid method")
	}
	return req, nil
}

// validateURL confines subrequests and rewrites to absolute http(s) URLs.
func validateURL(raw string) error {
	if strings.ContainsAny(raw, "\r\n") {
		return errors.New("URL contains control characters")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return err
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("unsupported scheme %q", u.Scheme)
	}
	if u.Host == "" {
		return errors.New("missing host")
	}
	return nil
}

// deliverHTTP invokes the subrequest callback with (error, response, data).
func (s *Session) deliverHTTP(pending *pendingRequest, res Subresult) {
	js := s.js
	var args []quickjs.Value
	if res.Err != nil {
		errVal, err := js.NewString(res.Err.Error())
		if err != nil {
			s.fail(ReasonException, err)
			return
		}
		args = []quickjs.Value{errVal, js.Null(), js.Null()}
	} else {
		resp := js.NewObject()
		resp.Set("status", js.NewInt64(int64(res.Response.Status)))
		headers, err := jsHeadersFromGo(js, res.Response.Headers)
		if err != nil {
			resp.Free()
			s.fail(ReasonException, err)
			return
		}
		resp.Set("headers", headers)
		headers.Free()
		var data quickjs.Value
		if pending.binary {
			data = js.NewUint8Array(res.Response.Body)
		} else {
			if !utf8.Valid(res.Response.Body) {
				resp.Free()
				errVal, err := js.NewString("response body is not valid UTF-8")
				if err != nil {
					s.fail(ReasonException, err)
					return
				}
				args = []quickjs.Value{errVal, resp, js.Null()}
				s.callJS(pending.callback, args)
				freeValues(args)
				return
			}
			str, err := js.NewString(string(res.Response.Body))
			if err != nil {
				resp.Free()
				s.fail(ReasonException, err)
				return
			}
			data = str
		}
		args = []quickjs.Value{js.Null(), resp, data}
	}
	s.callJS(pending.callback, args)
	freeValues(args)
}

func freeValues(values []quickjs.Value) {
	for _, v := range values {
		v.Free()
	}
}

// hostStoreWrite implements $persistentStore.write(value, key?).
func (s *Session) hostStoreWrite(js *quickjs.Context, _ quickjs.Value, args []quickjs.Value) (quickjs.Value, error) {
	if s.cfg.Store == nil {
		return js.NewBool(false), nil
	}
	key := s.storeKey(args, 1)
	if len(args) == 0 || args[0].IsNull() || args[0].IsUndefined() {
		return js.NewBool(s.cfg.Store.Delete(key)), nil
	}
	var text string
	if args[0].IsString() {
		text = args[0].String()
	} else {
		encoded, err := js.JSONStringify(args[0])
		if err != nil {
			return quickjs.Value{}, errors.New("value is not JSON serialisable")
		}
		text = encoded
	}
	return js.NewBool(s.cfg.Store.Write(key, text)), nil
}

// hostStoreRead implements $persistentStore.read(key?).
func (s *Session) hostStoreRead(js *quickjs.Context, _ quickjs.Value, args []quickjs.Value) (quickjs.Value, error) {
	if s.cfg.Store == nil {
		return js.Null(), nil
	}
	key := s.storeKey(args, 0)
	if value, ok := s.cfg.Store.Read(key); ok {
		str, err := js.NewString(value)
		if err != nil {
			return quickjs.Value{}, err
		}
		return str, nil
	}
	return js.Null(), nil
}

// storeKey resolves the optional key argument; the default key derives from
// the script path, exactly like Surge, and is not an isolation boundary.
func (s *Session) storeKey(args []quickjs.Value, index int) string {
	if len(args) > index && args[index].IsString() {
		if key := args[index].String(); key != "" {
			return key
		}
	}
	return "default-key:" + s.cfg.Spec.Path
}

// hostNotifyPost implements $notification.post with the bounded option set.
func (s *Session) hostNotifyPost(js *quickjs.Context, _ quickjs.Value, args []quickjs.Value) (quickjs.Value, error) {
	if s.cfg.InNotificationEvent {
		return quickjs.Value{}, errors.New("$notification.post is forbidden inside a notification event")
	}
	if s.cfg.Notifier == nil {
		return js.NewBool(false), nil
	}
	if len(args) < 1 || !args[0].IsString() {
		return quickjs.Value{}, errors.New("$notification.post expects a title")
	}
	n := Notification{Title: args[0].String()}
	if len(args) > 1 && args[1].IsString() {
		n.Subtitle = args[1].String()
	}
	if len(args) > 2 && args[2].IsString() {
		n.Body = args[2].String()
	}
	if len(args) > 3 && args[3].IsObject() {
		options := args[3]
		if v := options.Get("open-url"); v.IsString() {
			n.OpenURL = v.String()
			v.Free()
		} else {
			v.Free()
		}
		if v := options.Get("clipboard"); v.IsString() {
			n.Clipboard = v.String()
			v.Free()
		} else {
			v.Free()
		}
	}
	if len(n.Title) > 1024 || len(n.Subtitle) > 1024 || len(n.Body) > 4096 {
		return quickjs.Value{}, errors.New("notification text too long")
	}
	if err := s.cfg.Notifier.Post(n); err != nil {
		return js.NewBool(false), nil
	}
	return js.NewBool(true), nil
}
