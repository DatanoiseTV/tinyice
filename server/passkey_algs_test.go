package server

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"testing"

	"github.com/DatanoiseTV/tinyice/config"
	"github.com/go-webauthn/webauthn/protocol/webauthncbor"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
)

func TestPasskeyParametersHaveNoRSA(t *testing.T) {
	params := passkeyCredentialParameters()
	seen := map[webauthncose.COSEAlgorithmIdentifier]bool{}
	for _, p := range params {
		switch p.Algorithm {
		case webauthncose.AlgRS1, webauthncose.AlgRS256, webauthncose.AlgRS384, webauthncose.AlgRS512,
			webauthncose.AlgPS256, webauthncose.AlgPS384, webauthncose.AlgPS512:
			t.Errorf("RSA algorithm %d offered for new passkeys", p.Algorithm)
		}
		seen[p.Algorithm] = true
	}
	// ES256 is what nearly every authenticator in use implements.
	if !seen[webauthncose.AlgES256] || !seen[webauthncose.AlgEdDSA] {
		t.Errorf("ES256 and EdDSA must be offered, got %v", params)
	}
	if len(postQuantumPasskeyAlgorithms) > 0 && params[0].Algorithm != postQuantumPasskeyAlgorithms[0] {
		t.Errorf("post-quantum algorithm must come first, got %d", params[0].Algorithm)
	}
}

func storedPasskey(t *testing.T, name string, coseKey any) *config.PasskeyCredential {
	t.Helper()
	pub, err := webauthncbor.Marshal(coseKey)
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(webauthn.Credential{ID: []byte(name), PublicKey: pub})
	if err != nil {
		t.Fatal(err)
	}
	return &config.PasskeyCredential{ID: name, Name: name, RawCredential: base64.StdEncoding.EncodeToString(raw)}
}

func TestRSAPasskeysAreReported(t *testing.T) {
	rk, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ek, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	ecPub, err := ek.PublicKey.ECDH()
	if err != nil {
		t.Fatal(err)
	}
	pt := ecPub.Bytes() // 0x04 || X || Y
	rsaKey := webauthncose.RSAPublicKeyData{
		PublicKeyData: webauthncose.PublicKeyData{KeyType: int64(webauthncose.RSAKey), Algorithm: int64(webauthncose.AlgRS256)},
		Modulus:       rk.N.Bytes(),
		Exponent:      big.NewInt(int64(rk.E)).Bytes(),
	}
	ecKey := webauthncose.EC2PublicKeyData{
		PublicKeyData: webauthncose.PublicKeyData{KeyType: int64(webauthncose.EllipticKey), Algorithm: int64(webauthncose.AlgES256)},
		Curve:         int64(webauthncose.P256),
		XCoord:        pt[1:33],
		YCoord:        pt[33:],
	}
	users := map[string]*config.User{
		"alice": {Username: "alice", Passkeys: []*config.PasskeyCredential{
			storedPasskey(t, "laptop", rsaKey),
			storedPasskey(t, "phone", ecKey),
		}},
		"bob": nil,
	}
	got := rsaPasskeys(users)
	if len(got) != 1 || got[0] != "alice/laptop" {
		t.Fatalf("rsaPasskeys = %v, want [alice/laptop]", got)
	}
}
