package server

import (
	"crypto/rsa"
	"crypto/tls"
	"errors"
	"slices"

	"github.com/DatanoiseTV/tinyice/logger"
)

// TinyIce does not issue or serve RSA certificates. autocert keeps a second,
// RSA-2048 certificate ("<domain>+rsa") for clients it believes cannot verify
// ECDSA, and it judges that from TLS 1.2 cipher suites only, so a client that
// offers TLS 1.3 suites alone is handed the RSA certificate as well. The
// wrapper below decides per handshake: a client that can verify an ECDSA
// P-256 certificate gets the ECDSA one, any other client gets a handshake
// error and no RSA certificate is ordered for it.
//
// Key exchange is untouched: crypto/tls offers the hybrid post-quantum
// X25519MLKEM768 group by default and TLSConfig leaves CurvePreferences unset.

var errClientNeedsRSA = errors.New("tls: client cannot verify an ECDSA certificate and RSA certificates are disabled")

// clientAcceptsECDSAP256 reports whether the client can verify a certificate
// signed with ECDSA P-256 and SHA-256.
func clientAcceptsECDSAP256(hello *tls.ClientHelloInfo) bool {
	if slices.Contains(hello.SupportedVersions, tls.VersionTLS13) {
		// TLS 1.3 binds the certificate to signature_algorithms, which the
		// client must send; cipher suites do not name the certificate type.
		return slices.Contains(hello.SignatureSchemes, tls.ECDSAWithP256AndSHA256)
	}
	if hello.SignatureSchemes != nil && !slices.ContainsFunc(hello.SignatureSchemes, isECDSAScheme) {
		return false
	}
	if hello.SupportedCurves != nil && !slices.Contains(hello.SupportedCurves, tls.CurveP256) {
		return false
	}
	return slices.ContainsFunc(hello.CipherSuites, isECDHEECDSASuite)
}

func isECDSAScheme(s tls.SignatureScheme) bool {
	switch s {
	case tls.ECDSAWithSHA1, tls.ECDSAWithP256AndSHA256, tls.ECDSAWithP384AndSHA384, tls.ECDSAWithP521AndSHA512:
		return true
	}
	return false
}

func isECDHEECDSASuite(id uint16) bool {
	switch id {
	case tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA,
		tls.TLS_ECDHE_ECDSA_WITH_AES_256_CBC_SHA,
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_CBC_SHA256,
		tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256,
		tls.TLS_ECDHE_ECDSA_WITH_AES_256_GCM_SHA384,
		tls.TLS_ECDHE_ECDSA_WITH_CHACHA20_POLY1305:
		return true
	}
	return false
}

// ecdsaOnlyCertificates wraps an autocert GetCertificate so that it only
// ever obtains and returns ECDSA certificates.
func ecdsaOnlyCertificates(get func(*tls.ClientHelloInfo) (*tls.Certificate, error)) func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
	return func(hello *tls.ClientHelloInfo) (*tls.Certificate, error) {
		if !clientAcceptsECDSAP256(hello) {
			return nil, errClientNeedsRSA
		}
		// autocert picks the key type with TLS 1.2 rules: it wants an
		// ECDHE-ECDSA cipher suite and, if groups are listed, P-256 among
		// them. In TLS 1.3 neither says anything about the certificate,
		// which clientAcceptsECDSAP256 already checked against
		// signature_algorithms, so fill both in on a copy of the hello.
		if slices.Contains(hello.SupportedVersions, tls.VersionTLS13) {
			h := *hello
			if !slices.ContainsFunc(h.CipherSuites, isECDHEECDSASuite) {
				h.CipherSuites = append(slices.Clone(h.CipherSuites), tls.TLS_ECDHE_ECDSA_WITH_AES_128_GCM_SHA256)
			}
			if h.SupportedCurves != nil && !slices.Contains(h.SupportedCurves, tls.CurveP256) {
				h.SupportedCurves = append(slices.Clone(h.SupportedCurves), tls.CurveP256)
			}
			hello = &h
		}
		cert, err := get(hello)
		if err != nil {
			return nil, err
		}
		if _, isRSA := cert.PrivateKey.(*rsa.PrivateKey); isRSA {
			return nil, errClientNeedsRSA
		}
		return cert, nil
	}
}

// warnIfRSAKeyPair logs a warning when a manually configured certificate
// uses an RSA key. It is the operator's file, so it is still served.
func warnIfRSAKeyPair(certFile, keyFile string) {
	if certFile == "" || keyFile == "" {
		return
	}
	pair, err := tls.LoadX509KeyPair(certFile, keyFile)
	if err != nil {
		return // ServeTLS reports the load error itself.
	}
	if _, isRSA := pair.PrivateKey.(*rsa.PrivateKey); isRSA {
		logger.L.Warnf("cert_file %s uses an RSA key; replace it with an ECDSA P-256 or Ed25519 certificate", certFile)
	}
}
