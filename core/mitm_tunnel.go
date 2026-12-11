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
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"core/mitm"
	"core/script"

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

// displayURL is the URL every rule and script pattern matches and every
// capture shows. Default ports stay implicit, so a Surge pattern written for
// `example.com/path` matches the usual https exchange; non-default ports
// keep their explicit `:port`.
func displayURL(scheme, host, port, requestURI string) string {
	if (scheme == "https" && port == "443") || (scheme == "http" && port == "80") {
		return scheme + "://" + host + requestURI
	}
	return scheme + "://" + host + ":" + port + requestURI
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
			// An aborted request takes the whole connection down; leaving
			// the stream open would hang the client.
			if closeAfter {
				_ = conn.Close()
			}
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
	// rawURL is the original URL every rule matches; URL rewrite targets only
	// change where the upstream request goes, never what later rules match.
	rawURL := displayURL(scheme, host, port, req.URL.RequestURI())
	engine := mitmEngine()
	scripts := mitmScripts()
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

	// 1. Request Header Rewrite, every matching rule in order.
	requestHeaders := map[string][]string(req.Header)
	for _, kind := range engine.ApplyRequestHeaders(rawURL, requestHeaders) {
		x.Actions = append(x.Actions, mitm.Action{Kind: kind, Phase: "request"})
	}
	req.Header = http.Header(requestHeaders)
	x.RequestHeader = requestHeaders

	// 2. URL stage: the first terminating action short-circuits, otherwise
	// the first valid replacement wins and never chains.
	switch decision := engine.DecideURL(rawURL); decision.Action {
	case mitm.URLReject:
		x.Actions = append(x.Actions, mitm.Action{Kind: "reject", Phase: "request"})
		return nil, true
	case mitm.URLReject200:
		x.Actions = append(x.Actions, mitm.Action{Kind: "reject-200", Phase: "request"})
		return reject200Response(req), false
	case mitm.URLRedirect:
		x.Actions = append(x.Actions, mitm.Action{Kind: "redirect", Phase: "request", Detail: decision.Target})
		return redirectResponse(req, decision.Target, decision.Status), false
	case mitm.URLReplace:
		x.Actions = append(x.Actions, mitm.Action{Kind: "url-replace", Phase: "request", Detail: decision.Target})
		authority := host + ":" + port
		targetHost, targetPort, targetScheme, changed, err := applyURLTarget(req, authority, decision.Target)
		if err != nil {
			log.Warnln("[MITM] url rewrite target rejected for %s: %v", rawURL, err)
			break
		}
		x.URL = decision.Target
		if changed {
			// The TLS session to the original origin cannot carry a request
			// for another host: fall back to a fresh HTTP/1.1 session.
			host, port, scheme = targetHost, targetPort, targetScheme
			upstreamProto = "http/1.1"
			session = nil
		}
	}

	// 3. Request body: buffered when a body rule matches or the matched
	// request script declared requires-body, and the protocol allows a
	// full-body action; otherwise streamed untouched.
	var requestEntry *script.Entry
	if scripts != nil {
		requestEntry = scripts.MatchRequest(rawURL)
	}
	scriptNeedsBody := requestEntry != nil && requestEntry.Spec.RequiresBody
	var body []byte
	buffered := false
	if mayRewriteRequestBody(engine, rawURL, req) || (scriptNeedsBody && requestBodyProtocolOK(req)) {
		raw, complete, err := bufferBody(req.Body, mitm.RawBodyLimit)
		if err != nil {
			x.Error = err.Error()
			return errorResponse(req, http.StatusBadGateway), true
		}
		if !complete {
			req.Body = reassembleBody(raw, req.Body)
			if scriptNeedsBody {
				x.Actions = append(x.Actions, mitm.Action{Kind: "script-skip", Phase: "request", Detail: requestEntry.Spec.Name + ": body over the buffer limit"})
				requestEntry = nil
			}
		} else {
			buffered = true
			body = m.rewriteRequestBody(engine, rawURL, req, raw, x)
		}
	}

	// 3.5. Request script: the first matching http-request script runs after
	// the declarative stages. It sees the post-rule request and may rewrite,
	// mock or abort; any failure fails open onto the unscripted request.
	var httpContext *script.HTTPContext
	if requestEntry != nil {
		httpContext = &script.HTTPContext{
			URL:     displayURL(scheme, host, port, req.URL.RequestURI()),
			Method:  req.Method,
			Headers: map[string][]string(req.Header.Clone()),
			Binary:  requestEntry.Spec.BinaryBodyMode,
		}
		if scriptNeedsBody {
			decoded, ok := decodeBodyBounded(body, req.Header.Get("Content-Encoding"))
			if !ok {
				x.Actions = append(x.Actions, mitm.Action{Kind: "script-skip", Phase: "request", Detail: requestEntry.Spec.Name + ": body not decodable"})
				requestEntry = nil
			} else {
				httpContext.Body = decoded
				httpContext.HasBody = true
			}
		}
	}
	if requestEntry != nil {
		x.Actions = append(x.Actions, mitm.Action{Kind: "script", Phase: "request", Detail: requestEntry.Spec.Name})
		res, scriptErr := runMitmScript(req.Context(), m.Tunnel, requestEntry, script.Config{
			Trigger: script.TriggerHTTPRequest,
			Request: httpContext,
			Timeout: requestEntry.Spec.Timeout,
		})
		switch {
		case scriptErr != nil:
			x.Actions = append(x.Actions, mitm.Action{Kind: "script-error", Phase: "request", Detail: requestEntry.Spec.Name + ": " + scriptErr.Error()})
			log.Warnln("[MITM] request script %s failed for %s: %v", requestEntry.Spec.Name, rawURL, scriptErr)
		case res.Abort:
			x.Actions = append(x.Actions, mitm.Action{Kind: "script-abort", Phase: "request", Detail: requestEntry.Spec.Name})
			return nil, true
		case res.Synthetic != nil:
			x.Actions = append(x.Actions, mitm.Action{Kind: "script-response", Phase: "request", Detail: requestEntry.Spec.Name})
			resp := syntheticScriptResponse(req, res.Synthetic)
			recordSynthetic(x, id, resp, res.Synthetic.Body)
			return resp, false
		default:
			if res.URL != nil {
				targetHost, targetPort, targetScheme, changed, applyErr := applyURLTarget(req, host+":"+port, *res.URL)
				if applyErr != nil {
					log.Warnln("[MITM] script %s url target rejected for %s: %v", requestEntry.Spec.Name, rawURL, applyErr)
				} else {
					x.URL = *res.URL
					if changed {
						host, port, scheme = targetHost, targetPort, targetScheme
						upstreamProto = "http/1.1"
						session = nil
					}
				}
			}
			if res.Method != nil {
				req.Method = *res.Method
			}
			if res.Headers != nil {
				req.Header = http.Header(res.Headers)
			}
			if res.Body != nil {
				buffered = true
				body = res.Body
				finalizeBodyRewrite(req.Header, body)
			}
		}
	}
	if buffered {
		x.RequestSize = len(body)
		mitmState.store.PutBody(id, false, body)
	}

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

	sendBody, sendLength := requestBodyForSend(req, buffered, body)

	var resp *http.Response
	if upstreamProto == "h2" {
		cc, err := session.h2ClientConn(host, x)
		if err != nil {
			return errorResponse(req, http.StatusBadGateway), false
		}
		resp = m.h2RoundTripOnConn(cc, host, req, sendBody, sendLength, x)
		if resp == nil {
			return errorResponse(req, http.StatusBadGateway), false
		}
	} else {
		out := req.Clone(req.Context())
		out.RequestURI = ""
		out.URL.Scheme = ""
		out.URL.Host = ""
		out.Host = outboundHost(req, host)
		out.Body = sendBody
		out.ContentLength = sendLength
		removeHopByHop(out.Header)
		if err := out.Write(session.conn); err != nil {
			x.Error = err.Error()
			return errorResponse(req, http.StatusBadGateway), true
		}

		var err error
		resp, err = http.ReadResponse(session.reader, out)
		if err != nil {
			x.Error = err.Error()
			return errorResponse(req, http.StatusBadGateway), true
		}
	}

	// 4. Response Header Rewrite.
	responseHeaders := map[string][]string(resp.Header)
	for _, kind := range engine.ApplyResponseHeaders(rawURL, responseHeaders) {
		x.Actions = append(x.Actions, mitm.Action{Kind: kind, Phase: "response"})
	}
	resp.Header = http.Header(responseHeaders)

	// 5. Response body and response script, with the same conditional
	// buffering as the request. The script runs after the declarative
	// rewrite; any failure fails open onto the unscripted response.
	var responseEntry *script.Entry
	if scripts != nil {
		responseEntry = scripts.MatchResponse(rawURL)
	}
	declarativeBody := mayRewriteResponseBody(engine, rawURL, req, resp)
	scriptBuffer := responseEntry != nil && responseEntry.Spec.RequiresBody && responseBodyProtocolOK(req, resp)
	recordResponse := func() {
		x.Status = resp.StatusCode
		x.Reason = resp.Status
		x.ResponseHeader = map[string][]string(resp.Header)
		x.TTFB = int(time.Since(x.Start).Milliseconds())
	}
	if !declarativeBody && !scriptBuffer {
		if responseEntry != nil {
			x.Actions = append(x.Actions, mitm.Action{Kind: "script", Phase: "response", Detail: responseEntry.Spec.Name})
			if replaced := runResponseScript(req.Context(), m.Tunnel, responseEntry, resp, nil, false, x); replaced != nil {
				resp.Body = io.NopCloser(bytes.NewReader(replaced))
				resp.ContentLength = int64(len(replaced))
				x.ResponseSize = len(replaced)
				mitmState.store.PutBody(id, true, replaced)
			}
		}
		recordResponse()
		return resp, resp.Close
	}
	raw, complete, err := bufferBody(resp.Body, mitm.RawBodyLimit)
	if err != nil {
		// A failed network read is not fail-open territory: the buffered
		// prefix must never be written back as if it were the whole body.
		x.Error = err.Error()
		return errorResponse(req, http.StatusBadGateway), true
	}
	if !complete {
		resp.Body = reassembleBody(raw, resp.Body)
		if scriptBuffer {
			x.Actions = append(x.Actions, mitm.Action{Kind: "script-skip", Phase: "response", Detail: responseEntry.Spec.Name + ": body over the buffer limit"})
		}
		recordResponse()
		return resp, resp.Close
	}
	responseBody := rewriteResponseBody(engine, rawURL, resp, raw, x)
	if responseEntry != nil {
		scriptView, hasBody, skip := []byte(nil), false, false
		if responseEntry.Spec.RequiresBody {
			decoded, ok := decodeBodyBounded(responseBody, resp.Header.Get("Content-Encoding"))
			if !ok {
				skip = true
				x.Actions = append(x.Actions, mitm.Action{Kind: "script-skip", Phase: "response", Detail: responseEntry.Spec.Name + ": body not decodable"})
			} else {
				scriptView, hasBody = decoded, true
			}
		}
		if !skip {
			x.Actions = append(x.Actions, mitm.Action{Kind: "script", Phase: "response", Detail: responseEntry.Spec.Name})
			if replaced := runResponseScript(req.Context(), m.Tunnel, responseEntry, resp, scriptView, hasBody, x); replaced != nil {
				responseBody = replaced
			}
		}
	}
	x.ResponseSize = len(responseBody)
	mitmState.store.PutBody(id, true, responseBody)

	resp.Body = io.NopCloser(bytes.NewReader(responseBody))
	resp.ContentLength = int64(len(responseBody))
	removeHopByHop(resp.Header)

	recordResponse()
	return resp, resp.Close
}

// runResponseScript executes the matched http-response script and applies
// its result to resp: status and headers replace, a returned body reframes
// as identity. It returns the replacement body, or nil when the script left
// the body alone (and on any failure, which fails open).
func runResponseScript(ctx context.Context, tunnel C.Tunnel, entry *script.Entry, resp *http.Response, body []byte, hasBody bool, x *mitm.Exchange) []byte {
	scriptContext := &script.ResponseContext{
		Status:  resp.StatusCode,
		Headers: map[string][]string(resp.Header.Clone()),
		Body:    body,
		HasBody: hasBody,
		Binary:  entry.Spec.BinaryBodyMode,
	}
	res, err := runMitmScript(ctx, tunnel, entry, script.Config{
		Trigger:  script.TriggerHTTPResponse,
		Response: scriptContext,
		Timeout:  entry.Spec.Timeout,
	})
	if err != nil {
		x.Actions = append(x.Actions, mitm.Action{Kind: "script-error", Phase: "response", Detail: entry.Spec.Name + ": " + err.Error()})
		log.Warnln("[MITM] response script %s failed: %v", entry.Spec.Name, err)
		return nil
	}
	if res.Status != nil {
		resp.StatusCode = *res.Status
		resp.Status = fmt.Sprintf("%d %s", *res.Status, http.StatusText(*res.Status))
	}
	if res.Headers != nil {
		resp.Header = http.Header(res.Headers)
	}
	if res.Body != nil {
		finalizeBodyRewrite(resp.Header, res.Body)
		return res.Body
	}
	return nil
}

// rewriteRequestBody decodes, applies the request body rules and reframes on
// success. Any failure returns the untouched raw bytes with the original
// headers still in place.
func (m *mitmTunnel) rewriteRequestBody(engine *mitm.Engine, rawURL string, req *http.Request, raw []byte, x *mitm.Exchange) []byte {
	decoded, ok := decodeBodyBounded(raw, req.Header.Get("Content-Encoding"))
	if !ok || !utf8.Valid(decoded) {
		return raw
	}
	next, kinds := engine.ApplyRequestBody(rawURL, decoded)
	for _, kind := range kinds {
		x.Actions = append(x.Actions, mitm.Action{Kind: kind, Phase: "request"})
	}
	if len(kinds) == 0 || bytes.Equal(next, decoded) {
		return raw
	}
	finalizeBodyRewrite(req.Header, next)
	req.ContentLength = int64(len(next))
	return next
}

// rewriteResponseBody is the response twin of rewriteRequestBody.
func rewriteResponseBody(engine *mitm.Engine, rawURL string, resp *http.Response, raw []byte, x *mitm.Exchange) []byte {
	decoded, ok := decodeBodyBounded(raw, resp.Header.Get("Content-Encoding"))
	if !ok || !utf8.Valid(decoded) {
		return raw
	}
	next, kinds := engine.ApplyResponseBody(rawURL, decoded)
	for _, kind := range kinds {
		x.Actions = append(x.Actions, mitm.Action{Kind: kind, Phase: "response"})
	}
	if len(kinds) == 0 || bytes.Equal(next, decoded) {
		return raw
	}
	finalizeBodyRewrite(resp.Header, next)
	return next
}

// requestBodyProtocolOK is the request-side protocol matrix: chunked
// requests, Expect: 100-continue and declared trailers skip body actions.
func requestBodyProtocolOK(req *http.Request) bool {
	if req.Body == nil || len(req.TransferEncoding) > 0 || req.ContentLength < 0 {
		return false
	}
	return req.Header.Get("Expect") == "" && len(req.Trailer) == 0
}

// mayRewriteRequestBody adds the rule check to the request-side matrix.
func mayRewriteRequestBody(engine *mitm.Engine, rawURL string, req *http.Request) bool {
	return requestBodyProtocolOK(req) && engine.MayRewriteRequestBody(rawURL)
}

// responseBodyProtocolOK is the response-side matrix: HEAD, 1xx, 204, 304,
// 206, trailers, SSE, gRPC and upgrade responses stay streaming.
func responseBodyProtocolOK(req *http.Request, resp *http.Response) bool {
	if resp.Body == nil || req.Method == http.MethodHead {
		return false
	}
	if (resp.StatusCode >= 100 && resp.StatusCode < 200) || resp.StatusCode == http.StatusNoContent ||
		resp.StatusCode == http.StatusNotModified || resp.StatusCode == http.StatusPartialContent {
		return false
	}
	if len(resp.Trailer) > 0 {
		return false
	}
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	return !strings.Contains(contentType, "text/event-stream") && !strings.Contains(contentType, "application/grpc")
}

// mayRewriteResponseBody adds the rule check to the response-side matrix.
func mayRewriteResponseBody(engine *mitm.Engine, rawURL string, req *http.Request, resp *http.Response) bool {
	return responseBodyProtocolOK(req, resp) && engine.MayRewriteResponseBody(rawURL)
}

// bufferBody reads up to limit bytes. On overflow it returns the prefix with
// complete=false and leaves rc open for reassembly; on a network error the
// stream is no longer trustworthy and the caller aborts the exchange.
func bufferBody(rc io.ReadCloser, limit int64) (data []byte, complete bool, err error) {
	data, err = io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		_ = rc.Close()
		return nil, false, err
	}
	if int64(len(data)) > limit {
		return data, false, nil
	}
	_ = rc.Close()
	return data, true, nil
}

type reassembledBody struct {
	io.Reader
	closer io.Closer
}

func (b *reassembledBody) Close() error { return b.closer.Close() }

// reassembleBody restores the original byte stream exactly: the buffered
// prefix followed by the unread remainder, never a truncated writeback.
func reassembleBody(prefix []byte, rc io.ReadCloser) io.ReadCloser {
	return &reassembledBody{Reader: io.MultiReader(bytes.NewReader(prefix), rc), closer: rc}
}

// finalizeBodyRewrite reframes a modified body as identity: the content
// encoding and every validator that no longer matches the bytes go away and
// the length is recomputed.
func finalizeBodyRewrite(h http.Header, body []byte) {
	h.Del("Content-Encoding")
	h.Del("Transfer-Encoding")
	for _, key := range []string{"ETag", "Content-Md5", "Digest", "Content-Digest"} {
		h.Del(key)
	}
	h.Set("Content-Length", strconv.Itoa(len(body)))
}

// decodeBodyBounded decodes one single content encoding under the decoded
// limit. Unknown, layered or oversized encodings simply do not decode, which
// the caller treats as "skip the body action".
func decodeBodyBounded(data []byte, encoding string) ([]byte, bool) {
	if strings.TrimSpace(encoding) == "" {
		return data, true
	}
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
	decoded, err := io.ReadAll(io.LimitReader(reader, mitm.DecodedBodyLimit+1))
	if err != nil || len(decoded) > mitm.DecodedBodyLimit {
		return nil, false
	}
	return decoded, true
}

func requestBodyForSend(req *http.Request, buffered bool, body []byte) (io.ReadCloser, int64) {
	if !buffered {
		return req.Body, req.ContentLength
	}
	return io.NopCloser(bytes.NewReader(body)), int64(len(body))
}

// applyURLTarget applies a URL rewrite target to the request and reports the
// origin it lands on, so the caller can open a fresh session when the host
// changed. Path-only replacements stay on the original origin.
func applyURLTarget(req *http.Request, originalAuthority, target string) (host, port, scheme string, changed bool, err error) {
	if strings.HasPrefix(target, "/") && !strings.HasPrefix(target, "//") {
		ref, parseErr := url.Parse(target)
		if parseErr != nil {
			return "", "", "", false, parseErr
		}
		req.URL.Path = ref.Path
		req.URL.RawPath = ref.RawPath
		req.URL.RawQuery = ref.RawQuery
		req.URL.ForceQuery = ref.ForceQuery
		return "", "", "", false, nil
	}
	u, parseErr := url.Parse(target)
	if parseErr != nil {
		return "", "", "", false, parseErr
	}
	if u.Scheme != "http" && u.Scheme != "https" || u.Host == "" {
		return "", "", "", false, errors.New("rewrite target is not an absolute http(s) URL")
	}
	req.URL = u
	req.Host = u.Host
	targetPort := u.Port()
	if targetPort == "" {
		if u.Scheme == "https" {
			targetPort = "443"
		} else {
			targetPort = "80"
		}
	}
	return u.Hostname(), targetPort, u.Scheme, !strings.EqualFold(u.Hostname()+":"+targetPort, originalAuthority), nil
}

// h2RoundTripOnConn sends one request over a shared HTTP/2 client connection.
// The caller owns cc's lifetime and must not close it per request: h2 streams
// are multiplexed and subsequent requests depend on the same connection. The
// body streams through untouched; buffering decisions belong to roundTrip.
func (m *mitmTunnel) h2RoundTripOnConn(cc *MH.ClientConn, host string, req *http.Request, body io.ReadCloser, length int64, x *mitm.Exchange) *http.Response {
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
		Body:          body,
		ContentLength: length,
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
	// The h2 transport replaces resp.Trailer after the stream ends, so the
	// values only exist once the body reaches EOF. Pre-allocate the outbound
	// map and have the body wrapper copy trailers into it in place on
	// EOF/Close; readers must consume the body before consulting Trailer.
	trailer := http.Header{}
	return &http.Response{
		Status:        resp.Status,
		StatusCode:    resp.StatusCode,
		Proto:         resp.Proto,
		ProtoMajor:    resp.ProtoMajor,
		ProtoMinor:    resp.ProtoMinor,
		Header:        http.Header(resp.Header.Clone()),
		Body:          &trailerSyncBody{ReadCloser: resp.Body, src: resp, dst: trailer},
		ContentLength: resp.ContentLength,
		Trailer:       trailer,
		Close:         resp.Close,
	}
}

// trailerSyncBody copies the h2 response's trailers into dst once the stream
// is fully consumed or closed, so callers reading the pre-allocated Trailer
// map after body EOF see the final values.
type trailerSyncBody struct {
	io.ReadCloser
	src  *MH.Response
	dst  http.Header
	done bool
}

func (b *trailerSyncBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.sync()
	}
	return n, err
}

func (b *trailerSyncBody) Close() error {
	err := b.ReadCloser.Close()
	b.sync()
	return err
}

func (b *trailerSyncBody) sync() {
	if b.done {
		return
	}
	b.done = true
	for key, values := range b.src.Trailer {
		b.dst[key] = append([]string(nil), values...)
	}
}

// h2RoundTripOn builds a throwaway client connection for a single request.
// It is used by tests that own conn and expect it closed when the call ends.
// The connection stays open until the response body reaches EOF or is
// closed: closing it earlier aborts the stream the caller is still reading.
func (m *mitmTunnel) h2RoundTripOn(conn net.Conn, host string, req *http.Request, body io.ReadCloser, length int64, x *mitm.Exchange) *http.Response {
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
	resp := m.h2RoundTripOnConn(cc, host, req, body, length, x)
	if resp == nil {
		_ = cc.Close()
		return nil
	}
	resp.Body = &connClosingBody{ReadCloser: resp.Body, close: cc.Close}
	return resp
}

// connClosingBody closes the throwaway h2 connection once the body is fully
// consumed or abandoned.
type connClosingBody struct {
	io.ReadCloser
	close func() error
	once  sync.Once
}

func (b *connClosingBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if err != nil {
		b.once.Do(func() { _ = b.close() })
	}
	return n, err
}

func (b *connClosingBody) Close() error {
	err := b.ReadCloser.Close()
	b.once.Do(func() { _ = b.close() })
	return err
}

func (m *mitmTunnel) h2RoundTripFull(conn net.Conn, host string, req *http.Request, body io.ReadCloser, length int64, x *mitm.Exchange, fingerprint utls.ClientHelloID, insecure bool) *http.Response {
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
	return m.h2RoundTripOn(client, host, req, body, length, x)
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

// reject200Response is the FlClash reject-200 extension: a final HTTP 200
// with an empty body and no validators, never a rewritten upstream status.
func reject200Response(req *http.Request) *http.Response {
	return &http.Response{
		Status:        "200 OK",
		StatusCode:    http.StatusOK,
		Proto:         req.Proto,
		ProtoMajor:    req.ProtoMajor,
		ProtoMinor:    req.ProtoMinor,
		Header:        http.Header{"Content-Length": []string{"0"}},
		Body:          io.NopCloser(bytes.NewReader(nil)),
		ContentLength: 0,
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
