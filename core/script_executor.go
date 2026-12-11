package core

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"

	"core/script"

	N "github.com/metacubex/mihomo/common/net"
	C "github.com/metacubex/mihomo/constant"
)

// subrequestBodyLimit bounds one $httpClient response body; larger responses
// fail the subrequest instead of growing the session's Go-side memory.
const subrequestBodyLimit = 1 << 20

// subrequestMaxRedirects bounds the auto-redirect chain of one subrequest.
const subrequestMaxRedirects = 5

// scriptExecutor routes script subrequests through the Core's outbound
// policy, exactly like an upstream session, but marked C.HTTP so the MITM
// pipeline never re-enters itself. One executor is cheap to build per run.
type scriptExecutor struct {
	tunnel C.Tunnel
}

func (e *scriptExecutor) Do(ctx context.Context, req script.Subrequest, callback func(script.Subresult)) {
	go func() {
		callback(e.do(ctx, req))
	}()
}

func (e *scriptExecutor) do(ctx context.Context, req script.Subrequest) script.Subresult {
	u, err := url.Parse(req.URL)
	if err != nil {
		return script.Subresult{Err: err}
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	metadata := &C.Metadata{
		NetWork: C.TCP,
		Type:    C.HTTPS,
		Host:    u.Hostname(),
		Process: probeProcess(probeSourceScript),
	}
	if u.Scheme == "http" {
		metadata.Type = C.HTTP
	}
	if parsed, convErr := strconv.ParseUint(port, 10, 16); convErr == nil {
		metadata.DstPort = uint16(parsed)
	}

	transport := &http.Transport{
		// Every dial opens a fresh pipe into the tunnel; pooling is off, so
		// no connection ever outlives its subrequest.
		DialContext: func(_ context.Context, _, _ string) (net.Conn, error) {
			left, right := N.Pipe()
			go e.tunnel.HandleTCPConn(right, metadata)
			return left, nil
		},
		DisableKeepAlives: true,
		// Subrequests speak HTTP/1.1 only: the response must fit the bounded
		// SubResponse shape and h2 over a pipe buys nothing here.
		TLSClientConfig: &tls.Config{NextProtos: []string{"http/1.1"}},
	}
	client := &http.Client{Transport: transport}
	if req.AutoRedirect {
		client.CheckRedirect = func(_ *http.Request, via []*http.Request) error {
			if len(via) >= subrequestMaxRedirects {
				return errors.New("too many redirects")
			}
			return nil
		}
	} else {
		client.CheckRedirect = func(_ *http.Request, _ []*http.Request) error {
			return http.ErrUseLastResponse
		}
	}
	if req.AutoCookie {
		// The jar lives and dies with this subrequest chain; nothing script
		// side persists between sessions.
		if jar, jarErr := cookiejar.New(nil); jarErr == nil {
			client.Jar = jar
		}
	}

	out, err := http.NewRequestWithContext(ctx, req.Method, req.URL, nil)
	if err != nil {
		return script.Subresult{Err: err}
	}
	for name, values := range req.Headers {
		for _, value := range values {
			out.Header.Add(name, value)
		}
	}
	if req.Body != nil {
		out.Body = io.NopCloser(bytes.NewReader(req.Body))
		out.ContentLength = int64(len(req.Body))
	}

	resp, err := client.Do(out)
	if err != nil {
		return script.Subresult{Err: err}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, subrequestBodyLimit+1))
	if err != nil {
		return script.Subresult{Err: err}
	}
	if len(body) > subrequestBodyLimit {
		return script.Subresult{Err: fmt.Errorf("response body exceeds %d bytes", subrequestBodyLimit)}
	}
	return script.Subresult{Response: &script.SubResponse{
		Status:  resp.StatusCode,
		Headers: map[string][]string(resp.Header),
		Body:    body,
	}}
}
