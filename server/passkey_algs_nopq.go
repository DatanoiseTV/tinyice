//go:build !go1.27

package server

import "github.com/go-webauthn/webauthn/protocol/webauthncose"

// postQuantumPasskeyAlgorithms is empty below Go 1.27: go-webauthn cannot
// verify ML-DSA there, so offering it would fail registrations.
var postQuantumPasskeyAlgorithms []webauthncose.COSEAlgorithmIdentifier
