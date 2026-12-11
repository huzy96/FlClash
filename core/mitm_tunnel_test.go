package core

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"os"
	"testing"
	"time"

	"core/mitm"

	MH "github.com/metacubex/http"
	N "github.com/metacubex/mihomo/common/net"
	C "github.com/metacubex/mihomo/constant"
	P "github.com/metacubex/mihomo/constant/provider"
	"github.com/metacubex/mihomo/tunnel"
	utls "github.com/metacubex/utls"
)

func clientHello(host string) []byte {
	name := []byte(host)
	listLen := 1 + 2 + len(name)
	dataLen := 2 + listLen
	ext := make([]byte, 4+dataLen)
	binary.BigEndian.PutUint16(ext[2:4], uint16(dataLen))
	binary.BigEndian.PutUint16(ext[4:6], uint16(listLen))
	binary.BigEndian.PutUint16(ext[7:9], uint16(len(name)))
	copy(ext[9:], name)

	body := []byte{0x03, 0x03}
	body = append(body, make([]byte, 32)...)
	body = append(body, 0)
	body = append(body, 0, 2, 0x13, 0x01)
	body = append(body, 1, 0)
	body = binary.BigEndian.AppendUint16(body, uint16(len(ext)))
	body = append(body, ext...)

	hello := []byte{0x01, byte(len(body) >> 16), byte(len(body) >> 8), byte(len(body))}
	hello = append(hello, body...)
	record := []byte{0x16, 0x03, 0x01, byte(len(hello) >> 8), byte(len(hello))}
	return append(record, hello...)
}

func TestSniffSNIReadsHostBeforeRouting(t *testing.T) {
	up, down := net.Pipe()
	defer up.Close()
	defer down.Close()
	buffered := N.NewBufferedConn(down)
	wire := clientHello("www.bilibili.com")
	go func() {
		_, _ = up.Write(wire)
	}()
	if got := sniffSNI(buffered); got != "www.bilibili.com" {
		t.Fatalf("sniffSNI = %q, want www.bilibili.com", got)
	}
	if got := sniffSNI(buffered); got != "www.bilibili.com" {
		t.Fatalf("second sniffSNI = %q, want www.bilibili.com", got)
	}
}

func TestDecryptUsesSNIWhenMetadataHasOnlyFakeIP(t *testing.T) {
	md := &C.Metadata{
		NetWork: C.TCP,
		Type:    C.SOCKS5,
		DstIP:   netip.MustParseAddr("198.18.0.42"),
		DstPort: 443,
	}
	initMitmLocked(t.TempDir())
	if _, err := mitmAuthority().Generate(); err != nil {
		t.Fatal(err)
	}
	old := mitmState.engine
	mitmState.engine = mitm.Compile(mitm.Rules{Hostname: []string{"*.bilibili.com"}})
	defer func() { mitmState.engine = old }()

	if !mitmEngine().ShouldDecrypt("www.bilibili.com") {
		t.Fatal("hostname rule did not match the SNI")
	}
	if mitmEngine().ShouldDecrypt(md.DstIP.String()) {
		t.Fatal("fake IP should not match the hostname rule")
	}
}

func TestSniffSNIWithNoServerName(t *testing.T) {
	up, down := net.Pipe()
	defer up.Close()
	defer down.Close()
	buffered := N.NewBufferedConn(down)
	wire := clientHello("")
	go func() {
		_, _ = up.Write(wire)
	}()
	if got := sniffSNI(buffered); got != "" {
		t.Fatalf("sniffSNI = %q, want empty", got)
	}
}

func TestMitmTunnelKeepsProviderInterface(t *testing.T) {
	wrapped := mitmTunnelFor(tunnel.Tunnel)
	if _, ok := wrapped.(P.Tunnel); !ok {
		t.Fatal("sing-tun requires the provider tunnel interface")
	}
	if wrapped.(P.Tunnel).RuleUpdateCallback() == nil {
		t.Fatal("the provider callback was not delegated")
	}
}

func TestSniffDecidesByContentNotPort(t *testing.T) {
	if !isTLSRecord([]byte{0x16, 0x03, 0x01}) {
		t.Fatal("TLS ClientHello was not recognised")
	}
	if isTLSRecord([]byte{'G', 'E', 'T'}) {
		t.Fatal("an HTTP request was taken for TLS")
	}
	for _, method := range []string{"GET", "POS", "PUT", "HEA", "DEL", "OPT", "PAT", "CON", "TRA"} {
		if !isHTTPMethod([]byte(method)) {
			t.Errorf("method prefix %q was not recognised", method)
		}
	}
	if isHTTPMethod([]byte{0x16, 0x03, 0x01}) {
		t.Fatal("TLS was taken for plaintext HTTP")
	}
}

func TestMitmHostPreference(t *testing.T) {
	md := &C.Metadata{Host: "a.test", SniffHost: "sniff.test", DstIP: netip.MustParseAddr("1.2.3.4")}
	if got := mitmHost(md); got != "a.test" {
		t.Fatalf("host = %q", got)
	}
	md.Host = ""
	if got := mitmHost(md); got != "sniff.test" {
		t.Fatalf("sniffed host = %q", got)
	}
	md.SniffHost = ""
	if got := mitmHost(md); got != "1.2.3.4" {
		t.Fatalf("IP fallback = %q", got)
	}
}

func TestLoadMitmConfigDrivesRulesAndIntercept(t *testing.T) {
	home := t.TempDir()
	previous := C.Path.HomeDir()
	C.SetHomeDir(home)
	t.Cleanup(func() {
		C.SetHomeDir(previous)
		mitmIntercept.Store(false)
		setMitmRules(mitm.Rules{})
		initMitmLocked(home)
	})

	initMitmLocked(home)
	if _, err := mitmAuthority().Generate(); err != nil {
		t.Fatal(err)
	}

	configYAML := `
port: 7890
mitm:
  decrypt-tls: true
  hostname:
    - a.test
  url-rewrite:
    - ^https://a\.test/ad - reject
`
	if err := os.WriteFile(runningConfigPath(), []byte(configYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	loadMitmConfig()
	if !mitmIntercept.Load() {
		t.Fatal("decrypt-tls did not enable interception")
	}
	if !mitmEngine().ShouldDecrypt("a.test") || mitmEngine().ShouldDecrypt("b.test") {
		t.Fatal("hostname rules were not applied")
	}
	if decision := mitmEngine().DecideURL("https://a.test/ad"); decision.Action != mitm.URLReject {
		t.Fatal("url-rewrite rule was not applied")
	}

	// The UI's HTTPS decryption switch is written as "enable"; decrypt-tls is
	// only the separate "decrypt untrusted" option.
	enableOnly := `
mitm:
  enable: true
`
	if err := os.WriteFile(runningConfigPath(), []byte(enableOnly), 0o600); err != nil {
		t.Fatal(err)
	}
	loadMitmConfig()
	if !mitmIntercept.Load() {
		t.Fatal("enable did not turn on interception")
	}
	off := `
mitm:
  enable: false
`
	if err := os.WriteFile(runningConfigPath(), []byte(off), 0o600); err != nil {
		t.Fatal(err)
	}
	loadMitmConfig()
	if mitmIntercept.Load() {
		t.Fatal("interception stayed on with the switch off")
	}

	withoutCA := `
mitm:
  decrypt-tls: true
`
	if err := os.WriteFile(runningConfigPath(), []byte(withoutCA), 0o600); err != nil {
		t.Fatal(err)
	}
	// A missing host section is fine, but without the CA in the runtime the
	// switch must stay off so traffic is never broken by an unusable decrypt.
	initMitmLocked(t.TempDir())
	loadMitmConfig()
	if mitmIntercept.Load() {
		t.Fatal("interception stayed on without a CA")
	}
}

func TestAppFromMetadata(t *testing.T) {
	if app := appFromMetadata(&C.Metadata{}); app != nil {
		t.Fatalf("empty metadata produced %+v", app)
	}
	app := appFromMetadata(&C.Metadata{Process: "com.tencent.mm", ProcessPath: "/data/app/base.apk", Uid: 10123})
	if app == nil || app.Process != "com.tencent.mm" || app.ProcessPath != "/data/app/base.apk" || app.UID == nil || *app.UID != 10123 {
		t.Fatalf("app = %+v", app)
	}
}

func TestOutboundHostKeepsOriginalHostHeader(t *testing.T) {
	req := &http.Request{Host: "app.bilibili.com"}
	if got := outboundHost(req, "app.bilibili.com"); got != "app.bilibili.com" {
		t.Fatalf("host = %q, want the original Host header without a port", got)
	}
	empty := &http.Request{}
	if got := outboundHost(empty, "app.bilibili.com"); got != "app.bilibili.com" {
		t.Fatalf("fallback host = %q", got)
	}
}

func TestUTLSClientHelloCanBeSniffed(t *testing.T) {
	client, server := net.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		u := utls.UClient(client, &utls.Config{
			ServerName: "www.bilibili.com",
			NextProtos: []string{"http/1.1"},
			MinVersion: tls.VersionTLS12,
		}, utls.HelloAndroid_11_OkHttp)
		_ = u.Handshake()
	}()

	host := sniffSNI(N.NewBufferedConn(server))
	_ = server.Close()
	<-done
	if host != "www.bilibili.com" {
		t.Fatalf("sniffed host = %q, want www.bilibili.com", host)
	}
}

func TestSniffALPNReadsClientOffer(t *testing.T) {
	client, server := net.Pipe()
	defer server.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		u := utls.UClient(client, &utls.Config{
			ServerName: "test.local",
			NextProtos: []string{"h2", "http/1.1"},
			MinVersion: tls.VersionTLS12,
		}, utls.HelloGolang)
		_ = u.Handshake()
	}()
	offer := sniffALPN(N.NewBufferedConn(server))
	_ = server.Close()
	<-done
	if len(offer) != 2 || offer[0] != "h2" || offer[1] != "http/1.1" {
		t.Fatalf("ALPN offer = %v, want [h2 http/1.1]", offer)
	}
}

func TestGetConfigForClientReadsRealALPN(t *testing.T) {
	for _, tc := range []struct {
		name   string
		offers []string
	}{
		{"grpc client only h2", []string{"h2"}},
		{"browser h2 and h1", []string{"h2", "http/1.1"}},
		{"plain http1", []string{"http/1.1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			clientConn, serverConn := net.Pipe()
			defer clientConn.Close()
			defer serverConn.Close()

			got := make(chan []string, 1)
			cfg := &tls.Config{MinVersion: tls.VersionTLS12}
			cfg.GetConfigForClient = func(info *tls.ClientHelloInfo) (*tls.Config, error) {
				got <- append([]string(nil), info.SupportedProtos...)
				return &tls.Config{
					Certificates: []tls.Certificate{testH2ServerCert(t)},
					MinVersion:   tls.VersionTLS12,
					NextProtos:   tc.offers,
				}, nil
			}
			serverDone := make(chan error, 1)
			go func() {
				s := tls.Server(serverConn, cfg)
				serverDone <- s.Handshake()
			}()

			client := tls.Client(clientConn, &tls.Config{
				InsecureSkipVerify: true,
				NextProtos:         tc.offers,
				MinVersion:         tls.VersionTLS12,
			})
			_ = client.Handshake()

			offer := <-got
			if len(offer) != len(tc.offers) {
				t.Fatalf("offered ALPN = %v, want %v", offer, tc.offers)
			}
			for i := range offer {
				if offer[i] != tc.offers[i] {
					t.Fatalf("offered ALPN = %v, want %v", offer, tc.offers)
				}
			}
		})
	}
}

func TestDecodeBodyHandlesContentEncodings(t *testing.T) {
	plain := []byte(`{"code":0,"message":"OK"}`)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if _, err := gz.Write(plain); err != nil {
		t.Fatal(err)
	}
	_ = gz.Close()

	for _, tc := range []struct {
		name string
		data []byte
		enc  string
	}{
		{"gzip", buf.Bytes(), "gzip"},
		{"gzip-case", buf.Bytes(), " GZip "},
		{"plain", plain, "identity"},
		{"unknown", plain, "zstd"},
	} {
		got, ok := decodeBodyBounded(tc.data, tc.enc)
		if tc.enc == "gzip" || tc.enc == " GZip " {
			if !ok || string(got) != string(plain) {
				t.Fatalf("%s: decode failed or wrong: %q", tc.name, got)
			}
		} else if ok {
			t.Fatalf("%s: should not decode %q", tc.name, tc.enc)
		}
	}
}

func testH2ServerCert(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "test.local"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Hour),
		DNSNames:     []string{"test.local"},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestOkHttpFingerprintNegotiatesH2OnlyWithInjectedALPN(t *testing.T) {
	cert := testH2ServerCert(t)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{"h2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			_ = conn.(*tls.Conn).Handshake()
			_ = conn.Close()
		}
	}()

	// Mirrors openUpstream: the OkHttp preset has no ALPN extension, so the
	// h2 offer only reaches the wire after the two-stage rebuild.
	handshake := func(inject bool) string {
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		client := utls.UClient(conn, &utls.Config{
			ServerName:         "test.local",
			NextProtos:         []string{"h2"},
			MinVersion:         tls.VersionTLS12,
			InsecureSkipVerify: true,
		}, utls.HelloAndroid_11_OkHttp)
		if err := client.BuildHandshakeState(); err != nil {
			t.Fatal(err)
		}
		if inject {
			client.Extensions = append(client.Extensions, &utls.ALPNExtension{AlpnProtocols: []string{"h2"}})
			if err := client.BuildHandshakeState(); err != nil {
				t.Fatal(err)
			}
		}
		if err := client.Handshake(); err != nil {
			t.Fatal(err)
		}
		return client.ConnectionState().NegotiatedProtocol
	}

	if got := handshake(false); got == "h2" {
		t.Fatalf("without injection the OkHttp fingerprint unexpectedly negotiated h2")
	}
	if got := handshake(true); got != "h2" {
		t.Fatalf("with ALPN injection negotiated %q, want h2", got)
	}
}

func TestH2RoundTripKeepsProtoAndTrailer(t *testing.T) {
	cert := testH2ServerCert(t)
	listener, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{
		Certificates: []tls.Certificate{cert},
		NextProtos:   []string{"h2"},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()

	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		base := &MH.Server{}
		server := &MH.Http2Server{}
		handler := MH.HandlerFunc(func(w MH.ResponseWriter, r *MH.Request) {
			w.Header().Set("Content-Type", "application/grpc")
			w.Header().Set(MH.TrailerPrefix+"Grpc-Status", "0")
			w.Header().Set(MH.TrailerPrefix+"Grpc-Message", "")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte("grpc-body"))
		})
		server.ServeConn(conn, &MH.Http2ServeConnOpts{BaseConfig: base, Handler: handler})
	}()

	end := make(chan *http.Response, 1)
	go func() {
		conn, err := net.Dial("tcp", listener.Addr().String())
		if err != nil {
			end <- nil
			return
		}
		m := &mitmTunnel{}
		req, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://test.local/svc/Method", bytes.NewReader([]byte("req")))
		req.URL.Host = ""
		req.URL.Scheme = ""
		x := &mitm.Exchange{}
		resp := m.h2RoundTripFull(conn, "test.local", req, io.NopCloser(bytes.NewReader([]byte("req"))), 3, x, utls.HelloGolang, true)
		end <- resp
	}()

	select {
	case resp := <-end:
		if resp == nil {
			t.Fatal("h2RoundTrip returned nil")
		}
		if resp.ProtoMajor != 2 {
			t.Fatalf("proto major = %d, want 2", resp.ProtoMajor)
		}
		body, _ := io.ReadAll(resp.Body)
		if string(body) != "grpc-body" {
			t.Fatalf("body = %q", body)
		}
		_ = resp.Body.Close()
		if resp.Trailer.Get("Grpc-Status") != "0" {
			t.Fatalf("grpc-status trailer = %q (all: %#v)", resp.Trailer.Get("Grpc-Status"), resp.Trailer)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("h2RoundTrip timed out")
	}
}

func TestTLSConfigDefaultsToHTTP1AndCanOfferH2(t *testing.T) {
	dir := t.TempDir()
	authority := mitm.NewAuthority(dir)
	if _, err := authority.Generate(); err != nil {
		t.Fatal(err)
	}
	cfg, err := authority.TLSConfig("test.local")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.NextProtos) != 1 || cfg.NextProtos[0] != "http/1.1" {
		t.Fatalf("default NextProtos = %v, want [http/1.1]", cfg.NextProtos)
	}
	cfg, err = authority.TLSConfig("test.local", "h2", "http/1.1")
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.NextProtos) != 2 || cfg.NextProtos[0] != "h2" {
		t.Fatalf("explicit NextProtos = %v, want [h2 http/1.1]", cfg.NextProtos)
	}
}

func TestCaptureProtoUsesRequestNotConnectionBranch(t *testing.T) {
	for _, tc := range []struct {
		name        string
		request     string
		branchProto string
		want        string
	}{
		{"http1 on http1 branch", "HTTP/1.1", "http/1.1", "HTTP/1.1"},
		{"http1 on h2 branch", "HTTP/1.1", "h2", "HTTP/1.1"},
		{"h2 on h2 branch", "HTTP/2.0", "h2", "HTTP/2.0"},
		{"h2 on http1 branch", "HTTP/2.0", "http/1.1", "HTTP/2.0"},
		{"empty proto uses h2 branch", "", "h2", "HTTP/2.0"},
		{"empty proto uses http1 branch", "", "http/1.1", "HTTP/1.1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := captureProto(tc.request, tc.branchProto); got != tc.want {
				t.Fatalf("captureProto(%q, %q) = %q, want %q", tc.request, tc.branchProto, got, tc.want)
			}
		})
	}
}
