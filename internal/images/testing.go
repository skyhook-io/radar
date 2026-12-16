package images

import (
	"net/http"
	"testing"

	"github.com/google/go-containerregistry/pkg/authn"
)

// testRegistryTransport replaces the network guard for authenticated
// inspection, so tests in other packages can serve a fake registry. It is
// honored only in test binaries.
var testRegistryTransport http.RoundTripper

// testSourceRadarKeychain overrides SourceReader's ambient "radar" keychain
// in test binaries so cross-package handler tests can exercise ambient
// credential cache isolation deterministically without host Docker config.
var testSourceRadarKeychain authn.Keychain

// SetTestRegistryTransport makes authenticated image inspection send every
// registry request to rt and returns the previous value. It panics outside a
// test binary.
func SetTestRegistryTransport(rt http.RoundTripper) http.RoundTripper {
	if !testing.Testing() {
		panic("images.SetTestRegistryTransport called outside a test")
	}
	previous := testRegistryTransport
	testRegistryTransport = rt
	return previous
}

// SetTestSourceRadarKeychain replaces the ambient "radar" keychain used by
// SourceReader and returns the previous value. It panics outside a test binary.
func SetTestSourceRadarKeychain(kc authn.Keychain) authn.Keychain {
	if !testing.Testing() {
		panic("images.SetTestSourceRadarKeychain called outside a test")
	}
	previous := testSourceRadarKeychain
	testSourceRadarKeychain = kc
	return previous
}
