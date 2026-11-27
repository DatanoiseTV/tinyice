package server

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/acme/autocert"
)

const testDomain = "example.test"

// writeCachedCert stores a self-signed certificate under the autocert cache
// key, in autocert's format (private key PEM followed by certificate PEM).
func writeCachedCert(t *testing.T, dir, key string, priv crypto.Signer) {
	t.Helper()
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: testDomain},
		DNSNames:     []string{testDomain},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(80 * 24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature | x509.KeyUsageKeyEncipherment,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, priv.Public(), priv)
	if err != nil {
		t.Fatal(err)
	}
	var blockType string
	var keyDER []byte
	switch k := priv.(type) {
	case *ecdsa.PrivateKey:
		blockType = "EC PRIVATE KEY"
		if keyDER, err = x509.MarshalECPrivateKey(k); err != nil {
			t.Fatal(err)
		}
	case *rsa.PrivateKey:
		blockType = "RSA PRIVATE KEY"
		keyDER = x509.MarshalPKCS1PrivateKey(k)
	}
	data := pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: keyDER})
	data = append(data, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})...)
	if err := os.WriteFile(filepath.Join(dir, key), data, 0o600); err != nil {
		t.Fatal(err)
	}
}

// newCachedManager returns an autocert.Manager whose cache already holds an
// ECDSA and an RSA certificate for testDomain, so no ACME traffic happens.
func newCachedManager(t *testing.T) *autocert.Manager {
	t.Helper()
	dir := t.TempDir()
	ec, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	writeCachedCert(t, dir, testDomain, ec)
	writeCachedCert(t, dir, testDomain+"+rsa", rk)
	return &autocert.Manager{
		Prompt:     autocert.AcceptTOS,
		HostPolicy: autocert.HostWhitelist(testDomain),
		Cache:      autocert.DirCache(dir),
	}
}

func isRSAKey(c *tls.Certificate) bool {
	_, ok := c.PrivateKey.(*rsa.PrivateKey)
	return ok
}

var (
	helloTLS12ECDSA = &tls.ClientHelloInfo{
		ServerName:        testDomain,
		CipherSuites:      []uint16{tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256, tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
		SupportedCurves:   []tls.CurveID{tls.X25519, tls.CurveP256},
		SignatureSchemes:  []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256, tls.PSSWithSHA256},
		SupportedVersions: []uint16{tls.VersionTLS12},
	}
	// A TLS 1.3-only client: no TLS 1.2 suites, so plain autocert takes it
	// for an RSA-only client.
	helloTLS13Only = &tls.ClientHelloInfo{
		ServerName:        testDomain,
		CipherSuites:      []uint16{tls.TLS_AES_128_GCM_SHA256, tls.TLS_CHACHA20_POLY1305_SHA256},
		SupportedCurves:   []tls.CurveID{tls.X25519MLKEM768, tls.X25519, tls.CurveP256},
		SignatureSchemes:  []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256, tls.PSSWithSHA256, tls.Ed25519},
		SupportedVersions: []uint16{tls.VersionTLS13},
	}
	// A TLS 1.3 client whose supported_groups has no P-256 (only the hybrid
	// post-quantum group). TLS 1.3 ties the certificate to
	// signature_algorithms only, but autocert also checks the groups.
	helloTLS13PQGroupOnly = &tls.ClientHelloInfo{
		ServerName:        testDomain,
		CipherSuites:      []uint16{tls.TLS_AES_128_GCM_SHA256},
		SupportedCurves:   []tls.CurveID{tls.X25519MLKEM768},
		SignatureSchemes:  []tls.SignatureScheme{tls.ECDSAWithP256AndSHA256, tls.PSSWithSHA256},
		SupportedVersions: []uint16{tls.VersionTLS13},
	}
	helloRSAOnly = &tls.ClientHelloInfo{
		ServerName:        testDomain,
		CipherSuites:      []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
		SupportedCurves:   []tls.CurveID{tls.CurveP256},
		SignatureSchemes:  []tls.SignatureScheme{tls.PKCS1WithSHA256},
		SupportedVersions: []uint16{tls.VersionTLS12},
	}
)

func TestECDSAOnlyCertificates(t *testing.T) {
	m := newCachedManager(t)
	get := ecdsaOnlyCertificates(m.GetCertificate)

	for _, tc := range []struct {
		name      string
		hello     *tls.ClientHelloInfo
		plainRSA  bool // what unwrapped autocert serves
		wantError bool
	}{
		{"tls12 ecdsa client", helloTLS12ECDSA, false, false},
		{"tls13-only client", helloTLS13Only, true, false},
		{"tls13 client without p256 group", helloTLS13PQGroupOnly, true, false},
		{"rsa-only client", helloRSAOnly, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plain, err := m.GetCertificate(tc.hello)
			if err != nil {
				t.Fatalf("autocert: %v", err)
			}
			if isRSAKey(plain) != tc.plainRSA {
				t.Fatalf("precondition: unwrapped autocert RSA=%v, want %v", isRSAKey(plain), tc.plainRSA)
			}
			cert, err := get(tc.hello)
			if tc.wantError {
				if err == nil {
					t.Fatalf("got a certificate (RSA=%v), want a handshake error", isRSAKey(cert))
				}
				return
			}
			if err != nil {
				t.Fatalf("GetCertificate: %v", err)
			}
			if isRSAKey(cert) {
				t.Fatal("served an RSA certificate")
			}
		})
	}
}

// TestECDSAOnlyHandshake runs real handshakes against the wrapped autocert
// TLS config: a current client gets ECDSA and the hybrid post-quantum key
// exchange, an RSA-only client is refused.
func TestECDSAOnlyHandshake(t *testing.T) {
	m := newCachedManager(t)
	srvCfg := m.TLSConfig()
	srvCfg.GetCertificate = ecdsaOnlyCertificates(m.GetCertificate)

	handshake := func(clientCfg *tls.Config) (tls.ConnectionState, error) {
		c1, c2 := net.Pipe()
		defer c1.Close()
		defer c2.Close()
		srvErr := make(chan error, 1)
		go func() {
			s := tls.Server(c2, srvCfg)
			srvErr <- s.HandshakeContext(context.Background())
			s.Close()
		}()
		cl := tls.Client(c1, clientCfg)
		err := cl.HandshakeContext(context.Background())
		st := cl.ConnectionState()
		c1.Close()
		<-srvErr
		return st, err
	}

	st, err := handshake(&tls.Config{ServerName: testDomain, InsecureSkipVerify: true})
	if err != nil {
		t.Fatalf("modern client: %v", err)
	}
	if _, ok := st.PeerCertificates[0].PublicKey.(*ecdsa.PublicKey); !ok {
		t.Fatalf("modern client got %T certificate key", st.PeerCertificates[0].PublicKey)
	}
	if st.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("key exchange %v, want X25519MLKEM768", st.CurveID)
	}

	st, err = handshake(&tls.Config{
		ServerName:         testDomain,
		InsecureSkipVerify: true,
		CurvePreferences:   []tls.CurveID{tls.X25519MLKEM768},
	})
	if err != nil {
		t.Fatalf("client offering only X25519MLKEM768: %v", err)
	}
	if _, ok := st.PeerCertificates[0].PublicKey.(*ecdsa.PublicKey); !ok || st.CurveID != tls.X25519MLKEM768 {
		t.Fatalf("PQ-only client got %T key over %v", st.PeerCertificates[0].PublicKey, st.CurveID)
	}

	_, err = handshake(&tls.Config{
		ServerName:         testDomain,
		InsecureSkipVerify: true,
		MaxVersion:         tls.VersionTLS12,
		CipherSuites:       []uint16{tls.TLS_ECDHE_RSA_WITH_AES_128_GCM_SHA256},
	})
	if err == nil {
		t.Fatal("RSA-only client completed a handshake")
	}
}
