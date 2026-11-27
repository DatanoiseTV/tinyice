package server

import (
	"encoding/base64"
	"encoding/json"
	"slices"

	"github.com/DatanoiseTV/tinyice/config"
	"github.com/go-webauthn/webauthn/protocol"
	"github.com/go-webauthn/webauthn/protocol/webauthncose"
	"github.com/go-webauthn/webauthn/webauthn"
)

// classicalPasskeyAlgorithms are the non-RSA algorithms offered for new
// passkeys, in order of preference. RS256/384/512 and PS256/384/512 from the
// library default are left out on purpose.
var classicalPasskeyAlgorithms = []webauthncose.COSEAlgorithmIdentifier{
	webauthncose.AlgEdDSA,
	webauthncose.AlgES256,
	webauthncose.AlgES384,
	webauthncose.AlgES512,
}

// passkeyCredentialParameters is the pubKeyCredParams list sent when a passkey
// is registered. go-webauthn rejects a credential whose algorithm is not on it.
func passkeyCredentialParameters() []protocol.CredentialParameter {
	algs := slices.Concat(postQuantumPasskeyAlgorithms, classicalPasskeyAlgorithms)
	params := make([]protocol.CredentialParameter, 0, len(algs))
	for _, alg := range algs {
		params = append(params, protocol.CredentialParameter{Type: protocol.PublicKeyCredentialType, Algorithm: alg})
	}
	return params
}

// rsaPasskeys returns "user/name" for every stored passkey with an RSA public
// key. They still sign in; the startup log asks for them to be replaced.
func rsaPasskeys(users map[string]*config.User) []string {
	var out []string
	for username, u := range users {
		if u == nil {
			continue
		}
		for _, pk := range u.Passkeys {
			raw, err := base64.StdEncoding.DecodeString(pk.RawCredential)
			if err != nil {
				continue
			}
			var cred webauthn.Credential
			if err := json.Unmarshal(raw, &cred); err != nil {
				continue
			}
			key, err := webauthncose.ParsePublicKey(cred.PublicKey)
			if err != nil {
				continue
			}
			if _, isRSA := key.(webauthncose.RSAPublicKeyData); isRSA {
				out = append(out, username+"/"+pk.Name)
			}
		}
	}
	return out
}
