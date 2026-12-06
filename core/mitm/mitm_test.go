package mitm

import (
	"bytes"
	"crypto/x509"
	"encoding/pem"
	"testing"
	"unicode/utf8"
)

func TestAuthorityGenerateAndReload(t *testing.T) {
	dir := t.TempDir()
	a := NewAuthority(dir)
	if got := a.Current(); got != nil {
		t.Fatalf("a fresh authority reported a CA: %+v", got)
	}
	cert, err := a.Generate()
	if err != nil {
		t.Fatal(err)
	}
	if cert.PEM == "" || cert.Fingerprint == "" || cert.Subject == "" {
		t.Fatalf("incomplete certificate: %+v", cert)
	}
	block, _ := pem.Decode([]byte(cert.PEM))
	if block == nil {
		t.Fatal("PEM is not decodable")
	}
	parsed, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if !parsed.IsCA {
		t.Fatal("generated certificate is not a CA")
	}
	if len(cert.Fingerprint) != 64 {
		t.Fatalf("fingerprint is not a SHA-256 hex digest: %q", cert.Fingerprint)
	}

	reloaded := NewAuthority(dir)
	if err := reloaded.Load(); err != nil {
		t.Fatal(err)
	}
	if reloaded.Current().Fingerprint != cert.Fingerprint {
		t.Fatal("reloaded CA differs from the generated one")
	}
	reloaded.Generate()
	if reloaded.Current().Fingerprint == cert.Fingerprint {
		t.Fatal("regeneration kept the old CA")
	}
}

func TestAuthorityIssuesHostLeaf(t *testing.T) {
	a := NewAuthority(t.TempDir())
	if _, err := a.Generate(); err != nil {
		t.Fatal(err)
	}
	leafPEM, err := a.Issue("example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode([]byte(leafPEM))
	leaf, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	if len(leaf.DNSNames) != 1 || leaf.DNSNames[0] != "example.com" {
		t.Fatalf("leaf SAN is %v, want [example.com]", leaf.DNSNames)
	}
	if leaf.IsCA {
		t.Fatal("leaf must not be a CA")
	}
	first, _ := a.leafTLS("example.com")
	second, _ := a.leafTLS("example.com")
	if first != second {
		t.Fatal("leaf cache did not reuse the certificate")
	}
	tlsConfig, err := a.TLSConfig("example.com:443")
	if err != nil || len(tlsConfig.Certificates) != 1 {
		t.Fatalf("TLSConfig failed: %v", err)
	}
}

func TestValidateReportsOnlyBadLines(t *testing.T) {
	rules := Rules{
		Hostname:   []string{"a.test", "*.b.test", "-blocked.test"},
		URLRewrite: []string{`^https://a\.test/x _ reject`, `^https://a\.test/old https://a.test/new 307`, "^[unclosed _ reject"},
		HeaderRewrite: []string{
			`^https://a\.test request-del X-Ad`,
			"^https://a.test missing-action",
		},
	}
	issues := Validate(rules)
	if len(issues["hostname"]) != 0 {
		t.Fatalf("hostname issues: %v", issues["hostname"])
	}
	if got := issues["url-rewrite"]; len(got) != 1 || got[0].Index != 2 {
		t.Fatalf("url-rewrite issues: %v", got)
	}
	if got := issues["header-rewrite"]; len(got) != 1 || got[0].Index != 1 {
		t.Fatalf("header-rewrite issues: %v", got)
	}
}

func TestEngineHostnameAndRewrite(t *testing.T) {
	e := Compile(Rules{
		Hostname:   []string{"*.b.test", "-blocked.b.test", "a.test"},
		URLRewrite: []string{`^https://a\.test/old https://a.test/new 307`, `^https://a\.test/ad - reject`},
		HeaderRewrite: []string{
			`^https://a\.test request-del X-Ad`,
			`^https://a\.test response-add X-Seen 1`,
		},
	})
	for _, tc := range []struct {
		host string
		want bool
	}{
		{"a.test", true},
		{"sub.b.test", true},
		{"blocked.b.test", false},
		{"other.test", false},
	} {
		if got := e.ShouldDecrypt(tc.host); got != tc.want {
			t.Errorf("ShouldDecrypt(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
	url, action, status, rewritten := e.RewriteURL("https://a.test/old")
	if !rewritten || url != "https://a.test/new" || action != "redirect" || status != 307 {
		t.Fatalf("redirect = %q %q %d %v", url, action, status, rewritten)
	}
	_, action, _, rewritten = e.RewriteURL("https://a.test/ad")
	if !rewritten || action != "reject" {
		t.Fatalf("reject = %q %v", action, rewritten)
	}
	headers := map[string][]string{"X-Ad": {"1"}}
	if kinds := e.RewriteRequestHeaders("https://a.test/old", headers); len(kinds) != 1 {
		t.Fatalf("header action kinds = %v", kinds)
	}
	if _, ok := headers["X-Ad"]; ok {
		t.Fatal("request-del left the header behind")
	}
}

func TestStoreCaptureAndQuery(t *testing.T) {
	s := NewStore()
	if s.Capturing() {
		t.Fatal("capture must start off")
	}
	if id := s.Add(&Exchange{Method: "GET"}); id != 0 {
		t.Fatal("captured an exchange while disabled")
	}
	s.SetCapture(true)
	ids := make([]int, 3)
	for i := range ids {
		ids[i] = s.Add(&Exchange{Method: "GET", URL: "https://a.test/", Connection: "c1"})
	}
	page := s.Query(nil, nil, 2)
	if !page.Capturing || len(page.Exchanges) != 2 || page.Held != 3 {
		t.Fatalf("first page = %+v", page)
	}
	if page.Exchanges[0].ID != ids[2] {
		t.Fatal("query is not newest first")
	}
	if page.Next == nil {
		t.Fatal("first page has no cursor")
	}
	next := s.Query(page.Next, nil, 2)
	if len(next.Exchanges) != 1 || next.Exchanges[0].ID != ids[0] {
		t.Fatalf("second page = %+v", next.Exchanges)
	}
	list := s.ForConnection("c1")
	if len(list.Exchanges) != 3 || !list.Capturing {
		t.Fatalf("connection list = %+v", list)
	}
	s.PutBody(ids[0], true, []byte("hello"))
	body := s.Body(ids[0], true)
	if body == nil || body.Data != "aGVsbG8=" || body.Truncated {
		t.Fatalf("body = %+v", body)
	}
	if s.Body(9999, true) != nil {
		t.Fatal("missing exchange returned a body")
	}
	s.SetCapture(false)
	if s.Capturing() {
		t.Fatal("capture did not stop")
	}
}

// The request list sends back QueryPage.Version as `since`, so a later poll
// must receive an exchange that was added or completed after that version -
// even though its id is lower than the version counter.
func TestQuerySinceTracksChangesNotIDs(t *testing.T) {
	s := NewStore()
	s.SetCapture(true)
	firstID := s.Add(&Exchange{Method: "GET", URL: "https://a.test/1"})
	first := s.Query(nil, nil, 64)
	since := first.Version

	secondID := s.Add(&Exchange{Method: "GET", URL: "https://a.test/2"})
	page := s.Query(nil, &since, 64)
	if len(page.Exchanges) != 1 || page.Exchanges[0].ID != secondID {
		t.Fatalf("after add, changes since %d = %+v, want id %d", since, page.Exchanges, secondID)
	}

	s.Complete(firstID, func(*Exchange) {})
	page = s.Query(nil, &since, 64)
	if len(page.Exchanges) != 2 {
		t.Fatalf("after complete, changes since %d = %+v, want both ids", since, page.Exchanges)
	}
	if page.Exchanges[0].ID != secondID || page.Exchanges[1].ID != firstID {
		t.Fatalf("completed page order = %+v", page.Exchanges)
	}
	if got := s.Query(nil, &page.Version, 64); len(got.Exchanges) != 0 {
		t.Fatalf("unchanged query = %+v, want empty", got.Exchanges)
	}
}

func TestTranscodeCharsetReadsDeclaredLabels(t *testing.T) {
	gbk := []byte{0xc4, 0xe3, 0xba, 0xc3}
	if got := TranscodeCharset(gbk, "GBK", false); string(got) != "你好" {
		t.Fatalf("GBK = %q, want 你好", got)
	}
	big5 := []byte{0xa7, 0x41, 0xa6, 0x6e}
	if got := TranscodeCharset(big5, "big5", false); string(got) != "你好" {
		t.Fatalf("big5 = %q, want 你好", got)
	}
}

func TestTranscodeCharsetRefusesUnknownLabelAndBadBytesUnlessLossy(t *testing.T) {
	if got := TranscodeCharset([]byte("a"), "nope", false); got != nil {
		t.Fatalf("unknown label = %q, want nil", got)
	}
	cut := []byte{0x61, 0xc4}
	if got := TranscodeCharset(cut, "gbk", false); got != nil {
		t.Fatalf("bad GBK without lossy = %q, want nil", got)
	}
	got := TranscodeCharset(cut, "gbk", true)
	if got == nil || !utf8.Valid(got) {
		t.Fatalf("bad GBK with lossy = %q, want valid UTF-8", got)
	}
	if !bytes.Contains(got, []byte("\ufffd")) {
		t.Fatalf("lossy GBK = %q, want a replacement rune", got)
	}
}

func TestTranscodeCharsetKeepsUTF8(t *testing.T) {
	original := []byte("hello 世界")
	got := TranscodeCharset(original, "utf-8", false)
	if string(got) != string(original) {
		t.Fatalf("utf-8 = %q, want %q", got, original)
	}
}
