package core

import (
	"bufio"
	"bytes"
	"compress/flate"
	"compress/gzip"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"core/mitm"

	"github.com/andybalholm/brotli"
	MH "github.com/metacubex/http"
	N "github.com/metacubex/mihomo/common/net"
	"github.com/metacubex/mihomo/common/utils"
	"github.com/metacubex/mihomo/component/process"
	"github.com/metacubex/mihomo/component/sniffer"
	C "github.com/metacubex/mihomo/constant"
	P "github.com/metacubex/mihomo/constant/provider"
	"github.com/metacubex/mihomo/log"
	utls "github.com/metacubex/utls"
)

const mitmBodyLimit = 1 << 20

var mitmIntercept atomic.Bool

// mitmTunnel wraps every inbound listener's tunnel. Embedding the interface
// leaves UDP and the NAT table to mihomo and only takes over TCP connections.
// The switch stays off until the host asks for decryption, so a disabled MITM
// adds nothing but one atomic load to each connection.
type mitmTunnel struct {
	C.Tunnel
	providers P.Tunnel
}

func mitmTunnelFor(inner C.Tunnel) C.Tunnel {
	providers, _ := inner.(P.Tunnel)
	return &mitmTunnel{Tunnel: inner, providers: providers}
}

func (m *mitmTunnel) Providers() map[string]P.ProxyProvider {
	if m.providers == nil {
		return nil
	}
	return m.providers.Providers()
}

func (m *mitmTunnel) RuleProviders() map[string]P.RuleProvider {
	if m.providers == nil {
		return nil
	}
	return m.providers.RuleProviders()
}

func (m *mitmTunnel) RuleUpdateCallback() *utils.Callback[P.RuleProvider] {
	if m.providers == nil {
		return nil
	}
	return m.providers.RuleUpdateCallback()
}

func (m *mitmTunnel) HandleTCPConn(conn net.Conn, md *C.Metadata) {
	// C.HTTP is mihomo's own injection from an HTTP inbound listener; it has
	// already parsed the request and must not be decrypted a second time.
	if !mitmIntercept.Load() || md == nil || md.Type == C.HTTP {
		m.Tunnel.HandleTCPConn(conn, md)
		return
	}
	buffered := N.NewBufferedConn(conn)
	head, err := buffered.Peek(3)
	if err != nil {
		m.Tunnel.HandleTCPConn(buffered, md)
		return
	}
	// strict mode only looks up the process when a PROCESS/UID rule asks for
	// it. A decrypted connection still needs the app icon, so resolve it once
	// before the metadata is copied into the upstream session.
	resolveProcess(md)
	switch {
	case isTLSRecord(head):
		if m.decrypt(buffered, md, sniffSNI(buffered)) {
			return
		}
	case isHTTPMethod(head):
		if m.plain(buffered, md) {
			return
		}
	}
	m.Tunnel.HandleTCPConn(buffered, md)
}

func resolveProcess(md *C.Metadata) {
	if md == nil || md.Process != "" {
		return
	}
	if name, err := process.FindPackageName(md); err == nil && name != "" {
		md.Process = name
	}
}

// sniffSNI reads the plaintext ClientHello before mihomo's own sniffer runs.
// Inbound TUN connections carry only a fake IP at this point, so hostname
// rules cannot match until the SNI is recovered here.
func peekClientHello(conn *N.BufferedConn) []byte {
	_ = conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	defer conn.SetReadDeadline(time.Time{})
	head, err := conn.Peek(5)
	if err != nil || !isTLSRecord(head) {
		return nil
	}
	recordLen := int(binary.BigEndian.Uint16(head[3:5]))
	want := 5 + recordLen
	if want > 1<<16 {
		want = 1 << 16
	}
	data, err := conn.Peek(want)
	if err != nil && len(data) == 0 {
		return nil
	}
	return data
}

func sniffSNI(conn *N.BufferedConn) string {
	data := peekClientHello(conn)
	if len(data) == 0 {
		return ""
	}
	name, err := sniffer.SniffTLS(data)
	if err != nil || name == nil {
		return ""
	}
	return strings.ToLower(*name)
}

// sniffALPN reads the protocols the client actually offered. The upstream
// choice is what decides the downstream protocol, not a hostname rule.
func sniffALPN(conn *N.BufferedConn) []string {
	data := peekClientHello(conn)
	if len(data) < 9 || data[5] != 0x01 {
		return nil
	}
	helloLen := int(data[6])<<16 | int(data[7])<<8 | int(data[8])
	if helloLen <= 34 || 9+helloLen > len(data) {
		return nil
	}
	body := data[9 : 9+helloLen]
	pos := 34
	if pos >= len(body) {
		return nil
	}
	pos += 1 + int(body[pos])
	if pos+2 > len(body) {
		return nil
	}
	pos += 2 + int(binary.BigEndian.Uint16(body[pos:]))
	if pos >= len(body) {
		return nil
	}
	pos += 1 + int(body[pos])
	if pos+2 > len(body) {
		return nil
	}
	extLen := int(binary.BigEndian.Uint16(body[pos:]))
	pos += 2
	end := pos + extLen
	if end > len(body) {
		return nil
	}
	for pos+4 <= end {
		kind := binary.BigEndian.Uint16(body[pos:])
		size := int(binary.BigEndian.Uint16(body[pos+2:]))
		pos += 4
		if size < 0 || pos+size > end {
			return nil
		}
		if kind == 16 && size >= 3 {
			list := body[pos : pos+size]
			count := int(binary.BigEndian.Uint16(list))
			q := 2
			var protocols []string
			for count > 0 && q < len(list) {
				n := int(list[q])
				q++
				if n == 0 || q+n > len(list) {
					return nil
				}
				protocols = append(protocols, string(list[q:q+n]))
				q += n
				count--
			}
			return protocols
		}
		pos += size
	}
	return nil
}

func isTLSRecord(head []byte) bool {
	return len(head) >= 2 && head[0] == 0x16 && head[1] == 0x03
}

func isHTTPMethod(head []byte) bool {
	if len(head) < 3 {
		return false
	}
	switch string(head[:3]) {
	case "GET", "POS", "PUT", "HEA", "DEL", "OPT", "PAT", "CON", "TRA":
		return true
	}
	return false
}

func mitmHost(md *C.Metadata) string {
	if md.Host != "" {
		return strings.TrimSuffix(md.Host, ".")
	}
	if md.SniffHost != "" {
		return strings.TrimSuffix(md.SniffHost, ".")
	}
	if md.DstIP.IsValid() {
		return md.DstIP.String()
	}
	return ""
}

func appFromMetadata(md *C.Metadata) *mitm.App {
	if md == nil || (md.Process == "" && md.ProcessPath == "" && md.Uid == 0) {
		return nil
	}
	app := &mitm.App{Process: md.Process, ProcessPath: md.ProcessPath}
	if md.Uid != 0 {
		uid := int(md.Uid)
		app.UID = &uid
	}
	return app
}

type upstreamSession struct {
	conn     net.Conn
	reader   *bufio.Reader
	metadata *C.Metadata
	protocol string
	h2cc     *MH.ClientConn
	h2mu     sync.Mutex
}

func (m *mitmTunnel) openUpstream(md *C.Metadata, host string, alpn []string) (*upstreamSession, error) {
	if len(alpn) == 0 {
		alpn = []string{"http/1.1"}
	}
	left, right := N.Pipe()
	metadata := *md
	metadata.Type = C.HTTPS
	metadata.Host = host
	go m.Tunnel.HandleTCPConn(right, &metadata)
	client := utls.UClient(left, &utls.Config{
		ServerName: host,
		NextProtos: alpn,
		MinVersion: tls.VersionTLS12,
	}, utls.HelloAndroid_11_OkHttp)
	// HelloAndroid_11_OkHttp's ClientHello spec has no ALPN extension. The
	// first build applies the preset; a second build (with status BuildByUtls)
	// skips the preset and only re-applies Extensions, so appending ALPN here
	// actually reaches the wire. Config.NextProtos alone would never be sent.
	if err := client.BuildHandshakeState(); err != nil {
		_ = left.Close()
		_ = right.Close()
		return nil, err
	}
	client.Extensions = append(client.Extensions, &utls.ALPNExtension{AlpnProtocols: alpn})
	if err := client.BuildHandshakeState(); err != nil {
		_ = left.Close()
		_ = right.Close()
		return nil, err
	}
	if err := client.Handshake(); err != nil {
		_ = left.Close()
		_ = right.Close()
		log.Warnln("[MITM] upstream TLS handshake failed for %s: %v", host, err)
		return nil, err
	}
	protocol := client.ConnectionState().NegotiatedProtocol
	if protocol == "" {
		protocol = "http/1.1"
	}
	log.Debugln("[MITM] upstream %s negotiated %s", host, protocol)
	return &upstreamSession{
		conn:     client,
		reader:   bufio.NewReader(client),
		metadata: &metadata,
		protocol: protocol,
	}, nil
}

func (s *upstreamSession) close() {
	if s == nil {
		return
	}
	if s.h2cc != nil {
		_ = s.h2cc.Close()
	}
	if s.conn != nil {
		_ = s.conn.Close()
	}
}

// h2ClientConn lazily builds one multiplexed HTTP/2 client over the already
// handshaken upstream TLS connection. All streams on this session share it,
// so closing it must happen in session.close rather than after each request.
// The context must outlive every request: binding it to the first stream's
// request context makes the transport close the shared connection as soon as
// that stream ends, which drops every later gRPC call.
func (s *upstreamSession) h2ClientConn(host string, x *mitm.Exchange) (*MH.ClientConn, error) {
	s.h2mu.Lock()
	defer s.h2mu.Unlock()
	if s.h2cc != nil && s.h2cc.Err() == nil {
		return s.h2cc, nil
	}
	protocols := &MH.Protocols{}
	protocols.SetUnencryptedHTTP2(true)
	transport := &MH.Transport{
		DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			return s.conn, nil
		},
		Protocols: protocols,
	}
	cc, err := transport.NewClientConn(context.Background(), "https", net.JoinHostPort(host, "443"))
	if err != nil {
		if x != nil {
			x.Error = err.Error()
		}
		return nil, err
	}
	s.h2cc = cc
	return cc, nil
}

func (m *mitmTunnel) decrypt(conn *N.BufferedConn, md *C.Metadata, sni string) bool {
	host := md.Host
	if host == "" {
		host = sni
	}
	if host == "" || !mitmEngine().ShouldDecrypt(host) {
		return false
	}
	authority := mitmAuthority()
	if authority.Current() == nil {
		return false
	}
	// The SNI is the real target on a TUN inbound: metadata carries only a
	// fake IP until mihomo's sniffer runs, which is too late for routing.
	if md.Host == "" && sni != "" {
		md.Host = sni
		md.SniffHost = sni
		md.DNSMode = C.DNSNormal
		md.DstIP = netip.Addr{}
	}
	// crypto/tls parses the ClientHello, so the offered ALPN is exact. Handshake
	// upstream with that list first, then advertise only the protocol it really
	// negotiated. This keeps both sides on one protocol: a gRPC client offering
	// only h2 stays h2, while a browser is not force-upgraded when the origin
	// answers over HTTP/1.1.
	var session *upstreamSession
	var once sync.Once
	cfg := &tls.Config{MinVersion: tls.VersionTLS12}
	cfg.GetConfigForClient = func(info *tls.ClientHelloInfo) (*tls.Config, error) {
		once.Do(func() {
			protos := info.SupportedProtos
			if len(protos) == 0 {
				protos = []string{"http/1.1"}
			}
			s, err := m.openUpstream(md, host, protos)
			if err != nil {
				log.Warnln("[MITM] upstream handshake failed for %s: %v", host, err)
				return
			}
			session = s
		})
		if session == nil {
			return nil, errors.New("upstream handshake failed")
		}
		proto := session.protocol
		// A client that offers only h2 is a gRPC endpoint: it cannot speak
		// HTTP/1.1 at all. Keep it on h2 even if the upstream probe fell back,
		// otherwise gRPC is downgraded and the origin answers grpc-status 2.
		offered := info.SupportedProtos
		if len(offered) > 0 {
			onlyH2 := true
			for _, p := range offered {
				if p != "h2" {
					onlyH2 = false
					break
				}
			}
			if onlyH2 {
				proto = "h2"
			}
		}
		log.Infoln("[MITM] client %s offered %v, upstream %s, downstream %s", host, offered, session.protocol, proto)
		return authority.TLSConfig(host, proto)
	}
	server := tls.Server(conn, cfg)
	if err := server.Handshake(); err != nil {
		_ = server.Close()
		if session != nil {
			session.close()
		}
		return true
	}
	// ALPN already decided the protocol. A client that negotiated h2 always
	// sends the h2 preface, so peeking for "PRI" here only adds a timeout that
	// misclassifies idle gRPC connections as HTTP/1.1.
	protocol := server.ConnectionState().NegotiatedProtocol
	log.Infoln("[MITM] client %s downstream negotiated %s", host, protocol)
	buffered := N.NewBufferedConn(server)
	if protocol == "h2" {
		go m.serveH2(buffered, md, session)
	} else {
		go m.serve(buffered, md, "https", session)
	}
	return true
}

func (m *mitmTunnel) plain(conn net.Conn, md *C.Metadata) bool {
	host := mitmHost(md)
	if host == "" || !mitmEngine().ShouldDecrypt(host) {
		return false
	}
	go m.serve(conn, md, "http", nil)
	return true
}

func (m *mitmTunnel) serve(conn net.Conn, md *C.Metadata, scheme string, session *upstreamSession) {
	defer conn.Close()
	defer session.close()
	reader := bufio.NewReader(conn)
	for {
		req, err := http.ReadRequest(reader)
		if err != nil {
			return
		}
		resp, closeAfter := m.roundTrip(req, md, scheme, "http/1.1", session)
		if resp == nil {
			return
		}
		if err := resp.Write(conn); err != nil || closeAfter || resp.Close || req.Close {
			return
		}
	}
}

func (m *mitmTunnel) serveH2(conn net.Conn, md *C.Metadata, session *upstreamSession) {
	defer conn.Close()
	defer session.close()
	base := &MH.Server{}
	server := &MH.Http2Server{MaxConcurrentStreams: 100}
	handler := MH.HandlerFunc(func(w MH.ResponseWriter, r *MH.Request) {
		resp, closeAfter := m.roundTripH2(r, md, session)
		if resp == nil {
			return
		}
		writeH2Response(w, resp)
		if closeAfter {
			_ = conn.Close()
		}
	})
	server.ServeConn(conn, &MH.Http2ServeConnOpts{
		BaseConfig: base,
		Handler:    handler,
	})
}

func mhRequestToStd(r *MH.Request) *http.Request {
	std := &http.Request{
		Method:        r.Method,
		URL:           r.URL,
		Proto:         r.Proto,
		ProtoMajor:    r.ProtoMajor,
		ProtoMinor:    r.ProtoMinor,
		Header:        http.Header(r.Header.Clone()),
		Body:          r.Body,
		ContentLength: r.ContentLength,
		Host:          r.Host,
		RequestURI:    r.RequestURI,
		RemoteAddr:    r.RemoteAddr,
	}
	return std.WithContext(r.Context())
}

func (m *mitmTunnel) roundTripH2(r *MH.Request, md *C.Metadata, session *upstreamSession) (*http.Response, bool) {
	req := mhRequestToStd(r)
	return m.roundTrip(req, md, "https", "h2", session)
}

func writeH2Response(w MH.ResponseWriter, resp *http.Response) {
	for key, values := range resp.Header {
		for _, value := range values {
			w.Header().Add(key, value)
		}
	}
	for key, values := range resp.Trailer {
		for _, value := range values {
			w.Header().Add(MH.TrailerPrefix+key, value)
		}
	}
	w.WriteHeader(resp.StatusCode)
	if resp.Body != nil {
		_, _ = io.Copy(w, resp.Body)
		_ = resp.Body.Close()
	}
}

func (m *mitmTunnel) roundTrip(req *http.Request, md *C.Metadata, scheme string, upstreamProto string, session *upstreamSession) (*http.Response, bool) {
	host := mitmHost(md)
	port := strconv.Itoa(int(md.DstPort))
	rawURL := scheme + "://" + host + ":" + port + req.URL.RequestURI()
	engine := mitmEngine()
	// The capture must record the protocol the client actually used on this
	// request. `upstreamProto` only selects the forwarding path; borrowing it
	// for the label would mark every request on an h2 connection as HTTP/2,
	// even one that arrived as HTTP/1.1.
	proto := captureProto(req.Proto, upstreamProto)
	log.Debugln("[MITM] capture %s %s request-proto=%q branch=%s", req.Method, host, req.Proto, upstreamProto)

	x := &mitm.Exchange{
		Method:         req.Method,
		URL:            rawURL,
		OriginalURL:    rawURL,
		Proto:          proto,
		Connection:     connectionID(md),
		RequestHeader:  map[string][]string(req.Header),
		ResponseHeader: map[string][]string{},
	}
	id := mitmState.store.Add(x)
	defer func() {
		if session != nil && session.metadata != nil {
			x.AppInfo = appFromMetadata(session.metadata)
		}
		mitmState.store.Complete(id, func(*mitm.Exchange) {})
	}()

	target, action, status, _ := engine.RewriteURL(rawURL)
	if strings.HasPrefix(action, "reject") {
		x.Actions = append(x.Actions, mitm.Action{Kind: "reject", Phase: "request", Detail: action})
		return syntheticResponse(req, action), false
	}
	if status != 0 {
		x.Actions = append(x.Actions, mitm.Action{Kind: "redirect", Phase: "request", Detail: target})
		return redirectResponse(req, target, status), false
	}

	requestHeaders := map[string][]string(req.Header)
	kinds := engine.RewriteRequestHeaders(rawURL, requestHeaders)
	for _, kind := range kinds {
		x.Actions = append(x.Actions, mitm.Action{Kind: kind, Phase: "request"})
	}
	req.Header = http.Header(requestHeaders)

	body, err := io.ReadAll(io.LimitReader(req.Body, mitmBodyLimit))
	if err != nil {
		body = nil
	}
	if req.Body != nil {
		_ = req.Body.Close()
	}
	x.RequestSize = len(body)
	mitmState.store.PutBody(id, false, body)

	if session == nil {
		left, right := N.Pipe()
		metadata := *md
		metadata.Type = C.HTTPS
		if scheme == "http" {
			metadata.Type = C.HTTP
		}
		metadata.Host = host
		go m.Tunnel.HandleTCPConn(right, &metadata)
		session = &upstreamSession{conn: left, reader: bufio.NewReader(left), metadata: &metadata, protocol: upstreamProto}
		defer session.close()
	}

	var resp *http.Response
	if upstreamProto == "h2" {
		cc, err := session.h2ClientConn(host, x)
		if err != nil {
			return errorResponse(req, http.StatusBadGateway), false
		}
		resp = m.h2RoundTripOnConn(cc, host, req, body, x)
		if resp == nil {
			return errorResponse(req, http.StatusBadGateway), false
		}
	} else {
		out := req.Clone(req.Context())
		out.RequestURI = ""
		out.URL.Scheme = ""
		out.URL.Host = ""
		out.Host = outboundHost(req, host)
		out.Body = io.NopCloser(bytes.NewReader(body))
		out.ContentLength = int64(len(body))
		removeHopByHop(out.Header)
		if err := out.Write(session.conn); err != nil {
			x.Error = err.Error()
			return errorResponse(req, http.StatusBadGateway), true
		}

		resp, err = http.ReadResponse(session.reader, out)
		if err != nil {
			x.Error = err.Error()
			return errorResponse(req, http.StatusBadGateway), true
		}
	}
	responseHeaders := map[string][]string(resp.Header)
	responseKinds := engine.RewriteResponseHeaders(rawURL, responseHeaders)
	for _, kind := range responseKinds {
		x.Actions = append(x.Actions, mitm.Action{Kind: kind, Phase: "response"})
	}
	resp.Header = http.Header(responseHeaders)

	responseBody, err := io.ReadAll(io.LimitReader(resp.Body, mitmBodyLimit))
	if err != nil {
		responseBody = nil
	}
	_ = resp.Body.Close()
	if len(resp.Trailer) > 0 {
		x.ResponseTrailer = map[string][]string(resp.Trailer)
	}
	decoded, ok := decodeBody(responseBody, resp.Header.Get("Content-Encoding"))
	if ok {
		responseBody = decoded
		resp.Header.Del("Content-Encoding")
	}
	rewrittenBody, bodyKinds := engine.RewriteResponseBody(rawURL, responseBody)
	for _, kind := range bodyKinds {
		x.Actions = append(x.Actions, mitm.Action{Kind: kind, Phase: "response"})
	}
	responseBody = rewrittenBody
	x.ResponseSize = len(responseBody)
	mitmState.store.PutBody(id, true, responseBody)

	resp.Body = io.NopCloser(bytes.NewReader(responseBody))
	resp.ContentLength = int64(len(responseBody))
	resp.Header.Set("Content-Length", strconv.Itoa(len(responseBody)))
	removeHopByHop(resp.Header)
	resp.Header.Del("Transfer-Encoding")

	x.Status = resp.StatusCode
	x.Reason = resp.Status
	x.ResponseHeader = map[string][]string(resp.Header)
	x.TTFB = int(time.Since(x.Start).Milliseconds())
	return resp, resp.Close
}

// h2RoundTripOnConn sends one request over a shared HTTP/2 client connection.
// The caller owns cc's lifetime and must not close it per request: h2 streams
// are multiplexed and subsequent requests depend on the same connection.
func (m *mitmTunnel) h2RoundTripOnConn(cc *MH.ClientConn, host string, req *http.Request, body []byte, x *mitm.Exchange) *http.Response {
	urlCopy := *req.URL
	if urlCopy.Host == "" {
		urlCopy.Host = net.JoinHostPort(outboundHost(req, host), "443")
	}
	if urlCopy.Scheme == "" {
		urlCopy.Scheme = "https"
	}
	out := &MH.Request{
		Method:        req.Method,
		URL:           &urlCopy,
		Header:        MH.Header(req.Header.Clone()),
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Host:          outboundHost(req, host),
		Proto:         "HTTP/2.0",
		ProtoMajor:    2,
		ProtoMinor:    0,
	}
	out = out.WithContext(req.Context())
	out.Header.Del("Connection")
	out.Header.Del("Proxy-Connection")
	out.Header.Del("Keep-Alive")
	out.Header.Del("Upgrade")
	out.Header.Del("Transfer-Encoding")

	resp, err := cc.RoundTrip(out)
	if err != nil {
		x.Error = err.Error()
		log.Warnln("[MITM] h2 round trip failed for %s %s: %v", req.Method, host, err)
		return nil
	}
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, mitmBodyLimit))
	_ = resp.Body.Close()
	if readErr != nil {
		x.Error = readErr.Error()
	}
	trailer := http.Header{}
	for key, values := range resp.Trailer {
		trailer[key] = append([]string(nil), values...)
	}
	return &http.Response{
		Status:        resp.Status,
		StatusCode:    resp.StatusCode,
		Proto:         resp.Proto,
		ProtoMajor:    resp.ProtoMajor,
		ProtoMinor:    resp.ProtoMinor,
		Header:        http.Header(resp.Header.Clone()),
		Body:          io.NopCloser(bytes.NewReader(respBody)),
		ContentLength: int64(len(respBody)),
		Trailer:       trailer,
		Close:         resp.Close,
	}
}

// h2RoundTripOn builds a throwaway client connection for a single request.
// It is used by tests that own conn and expect it closed when the call ends.
func (m *mitmTunnel) h2RoundTripOn(conn net.Conn, host string, req *http.Request, body []byte, x *mitm.Exchange) *http.Response {
	protocols := &MH.Protocols{}
	protocols.SetUnencryptedHTTP2(true)
	transport := &MH.Transport{
		DialTLSContext: func(context.Context, string, string) (net.Conn, error) {
			return conn, nil
		},
		Protocols: protocols,
	}
	cc, err := transport.NewClientConn(req.Context(), "https", net.JoinHostPort(host, "443"))
	if err != nil {
		x.Error = err.Error()
		return nil
	}
	defer cc.Close()
	return m.h2RoundTripOnConn(cc, host, req, body, x)
}

func (m *mitmTunnel) h2RoundTripFull(conn net.Conn, host string, req *http.Request, body []byte, x *mitm.Exchange, fingerprint utls.ClientHelloID, insecure bool) *http.Response {
	client := utls.UClient(conn, &utls.Config{
		ServerName:         host,
		NextProtos:         []string{"h2"},
		MinVersion:         tls.VersionTLS12,
		InsecureSkipVerify: insecure,
	}, fingerprint)
	if err := client.Handshake(); err != nil {
		x.Error = err.Error()
		_ = conn.Close()
		return nil
	}
	return m.h2RoundTripOn(client, host, req, body, x)
}

func decodeBody(data []byte, encoding string) ([]byte, bool) {
	var reader io.Reader
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "gzip":
		gz, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, false
		}
		defer gz.Close()
		reader = gz
	case "deflate":
		reader = flate.NewReader(bytes.NewReader(data))
	case "br":
		reader = brotli.NewReader(bytes.NewReader(data))
	default:
		return nil, false
	}
	decoded, err := io.ReadAll(io.LimitReader(reader, mitmBodyLimit+1))
	if err != nil || len(decoded) > mitmBodyLimit {
		return nil, false
	}
	return decoded, true
}

// captureProto normalizes the wire protocol of one request for the request
// list and HAR export. The request's own Proto is authoritative because ALPN
// describes a connection, not the individual requests carried on it. The
// fallback only covers clients that leave Proto empty.
func captureProto(requestProto, fallback string) string {
	switch strings.ToLower(strings.TrimSpace(requestProto)) {
	case "http/2.0", "http/2", "h2":
		return "HTTP/2.0"
	case "http/1.1", "http/1.0", "http/1":
		return "HTTP/1.1"
	}
	if strings.EqualFold(strings.TrimSpace(fallback), "h2") {
		return "HTTP/2.0"
	}
	return "HTTP/1.1"
}

func outboundHost(req *http.Request, fallback string) string {
	if req.Host != "" {
		return req.Host
	}
	return fallback
}

func removeHopByHop(h http.Header) {
	for _, key := range []string{
		"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate",
		"Proxy-Authorization", "Te", "Trailer", "Transfer-Encoding", "Upgrade",
	} {
		h.Del(key)
	}
}

func connectionID(md *C.Metadata) string {
	if md.Host != "" {
		return md.Host
	}
	if md.DstIP.IsValid() {
		return md.DstIP.String()
	}
	return ""
}

func syntheticResponse(req *http.Request, action string) *http.Response {
	var body []byte
	contentType := "text/plain; charset=utf-8"
	switch action {
	case "reject-img":
		contentType = "image/gif"
		body = []byte{0x47, 0x49, 0x46, 0x38, 0x39, 0x61, 0x01, 0x00, 0x01, 0x00, 0x80, 0x00, 0x00, 0x00, 0x00, 0x00, 0xff, 0xff, 0xff, 0x21, 0xf9, 0x04, 0x01, 0x00, 0x00, 0x00, 0x00, 0x2c, 0x00, 0x00, 0x00, 0x00, 0x01, 0x00, 0x01, 0x00, 0x00, 0x02, 0x02, 0x44, 0x01, 0x00, 0x3b}
	case "reject-dict":
		contentType = "application/json"
		body = []byte("{}")
	case "reject-array":
		contentType = "application/json"
		body = []byte("[]")
	}
	return &http.Response{
		Status:        "200 OK",
		StatusCode:    http.StatusOK,
		Proto:         req.Proto,
		ProtoMajor:    req.ProtoMajor,
		ProtoMinor:    req.ProtoMinor,
		Header:        http.Header{"Content-Type": []string{contentType}, "Content-Length": []string{strconv.Itoa(len(body))}},
		Body:          io.NopCloser(bytes.NewReader(body)),
		ContentLength: int64(len(body)),
		Request:       req,
	}
}

func redirectResponse(req *http.Request, target string, status int) *http.Response {
	return &http.Response{
		Status:        strconv.Itoa(status) + " " + http.StatusText(status),
		StatusCode:    status,
		Proto:         req.Proto,
		ProtoMajor:    req.ProtoMajor,
		ProtoMinor:    req.ProtoMinor,
		Header:        http.Header{"Location": []string{target}, "Content-Length": []string{"0"}},
		Body:          io.NopCloser(bytes.NewReader(nil)),
		ContentLength: 0,
		Request:       req,
	}
}

func errorResponse(req *http.Request, status int) *http.Response {
	text := http.StatusText(status)
	return &http.Response{
		Status:        strconv.Itoa(status) + " " + text,
		StatusCode:    status,
		Proto:         req.Proto,
		ProtoMajor:    req.ProtoMajor,
		ProtoMinor:    req.ProtoMinor,
		Header:        http.Header{"Content-Type": []string{"text/plain; charset=utf-8"}, "Content-Length": []string{strconv.Itoa(len(text))}},
		Body:          io.NopCloser(strings.NewReader(text)),
		ContentLength: int64(len(text)),
		Request:       req,
		Close:         true,
	}
}
