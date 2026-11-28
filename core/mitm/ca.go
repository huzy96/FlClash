package mitm

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Certificate is the wire shape of mitm.certificate and mitm.generateCertificate.
type Certificate struct {
	PEM         string    `json:"pem"`
	Fingerprint string    `json:"fingerprint"`
	Subject     string    `json:"subject"`
	NotBefore   time.Time `json:"not-before"`
	NotAfter    time.Time `json:"not-after"`
}

const (
	caCertFile = "mitm-ca.crt"
	caKeyFile  = "mitm-ca.key"
	caYears    = 10
	leafDays   = 365
)

// Authority owns the CA and the per-host leaf certificates it signs. The CA
// survives restarts because the host installs it into the system trust store.
type Authority struct {
	mu     sync.RWMutex
	dir    string
	cert   *x509.Certificate
	key    *rsa.PrivateKey
	leaves map[string]*tls.Certificate
}

func NewAuthority(dir string) *Authority {
	return &Authority{dir: dir, leaves: map[string]*tls.Certificate{}}
}

func (a *Authority) paths() (string, string) {
	return filepath.Join(a.dir, caCertFile), filepath.Join(a.dir, caKeyFile)
}

func (a *Authority) Current() *Certificate {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.cert == nil {
		return nil
	}
	return a.describe()
}

func (a *Authority) describe() *Certificate {
	return &Certificate{
		PEM:         string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: a.cert.Raw})),
		Fingerprint: hex.EncodeToString(sha256Sum(a.cert.Raw)),
		Subject:     a.cert.Subject.String(),
		NotBefore:   a.cert.NotBefore,
		NotAfter:    a.cert.NotAfter,
	}
}

func sha256Sum(b []byte) []byte {
	sum := sha256.Sum256(b)
	return sum[:]
}

// Load restores a previously generated CA; a missing file is not an error.
func (a *Authority) Load() error {
	certPath, keyPath := a.paths()
	certPEM, err := os.ReadFile(certPath)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	keyPEM, err := os.ReadFile(keyPath)
	if err != nil {
		return err
	}
	certBlock, _ := pem.Decode(certPEM)
	keyBlock, _ := pem.Decode(keyPEM)
	if certBlock == nil || keyBlock == nil {
		return errors.New("malformed CA files")
	}
	cert, err := x509.ParseCertificate(certBlock.Bytes)
	if err != nil {
		return err
	}
	key, err := x509.ParsePKCS1PrivateKey(keyBlock.Bytes)
	if err != nil {
		return err
	}
	a.mu.Lock()
	a.cert, a.key = cert, key
	a.leaves = map[string]*tls.Certificate{}
	a.mu.Unlock()
	return nil
}

// Generate replaces the CA. Existing captures are unaffected, but every cached
// leaf is dropped because its issuer is no longer trusted.
func (a *Authority) Generate() (*Certificate, error) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "FlClash MITM CA",
			Organization: []string{"FlClash"},
		},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(caYears, 0, 0),
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign | x509.KeyUsageDigitalSignature,
		BasicConstraintsValid: true,
		IsCA:                  true,
		MaxPathLen:            0,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(a.dir, 0o700); err != nil {
		return nil, err
	}
	certPath, keyPath := a.paths()
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)})
	if err := os.WriteFile(keyPath, keyPEM, 0o600); err != nil {
		return nil, err
	}
	if err := os.WriteFile(certPath, certPEM, 0o644); err != nil {
		return nil, err
	}
	a.mu.Lock()
	a.cert, a.key = cert, key
	a.leaves = map[string]*tls.Certificate{}
	out := a.describe()
	a.mu.Unlock()
	return out, nil
}

func (a *Authority) Issue(host string) (string, error) {
	leaf, err := a.leafTLS(host)
	if err != nil {
		return "", err
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: leaf.Certificate[0]})), nil
}

func (a *Authority) leafTLS(host string) (*tls.Certificate, error) {
	name := host
	if h, _, err := net.SplitHostPort(host); err == nil {
		name = h
	}
	name = strings.TrimSuffix(name, ".")
	a.mu.RLock()
	cached := a.leaves[name]
	cert, key := a.cert, a.key
	a.mu.RUnlock()
	if cached != nil {
		return cached, nil
	}
	if cert == nil || key == nil {
		return nil, errors.New("MITM CA is not generated")
	}
	leafKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return nil, err
	}
	now := time.Now().UTC()
	template := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.AddDate(0, 0, leafDays),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	if ip := net.ParseIP(name); ip != nil {
		template.IPAddresses = []net.IP{ip}
	} else {
		template.DNSNames = []string{name}
	}
	der, err := x509.CreateCertificate(rand.Reader, template, cert, &leafKey.PublicKey, key)
	if err != nil {
		return nil, err
	}
	leaf := &tls.Certificate{Certificate: [][]byte{der, cert.Raw}, PrivateKey: leafKey}
	a.mu.Lock()
	if a.cert == cert {
		a.leaves[name] = leaf
	}
	a.mu.Unlock()
	return leaf, nil
}

// TLSConfig serves the decrypted side of a CONNECT tunnel. The caller chooses
// the ALPN list; HTTP/1.1 is the safe default, and h2 is opt-in so a MITM never
// turns an HTTP/1.1 origin into an HTTP/2 connection by itself.
func (a *Authority) TLSConfig(host string, nextProtos ...string) (*tls.Config, error) {
	leaf, err := a.leafTLS(host)
	if err != nil {
		return nil, err
	}
	if len(nextProtos) == 0 {
		nextProtos = []string{"http/1.1"}
	}
	return &tls.Config{
		Certificates: []tls.Certificate{*leaf},
		MinVersion:   tls.VersionTLS12,
		NextProtos:   nextProtos,
	}, nil
}

func (a *Authority) Fingerprint() string {
	a.mu.RLock()
	defer a.mu.RUnlock()
	if a.cert == nil {
		return ""
	}
	return hex.EncodeToString(sha256Sum(a.cert.Raw))
}
