//go:build go1.27

package server

import "github.com/go-webauthn/webauthn/protocol/webauthncose"

// postQuantumPasskeyAlgorithms come first so an authenticator that implements
// ML-DSA (FIPS 204) creates a post-quantum passkey. go-webauthn verifies
// ML-DSA only when built with Go 1.27 or newer.
var postQuantumPasskeyAlgorithms = []webauthncose.COSEAlgorithmIdentifier{
	webauthncose.AlgMLDSA65,
	webauthncose.AlgMLDSA44,
	webauthncose.AlgMLDSA87,
}
