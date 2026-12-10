package clusterid

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"slices"
)

// CAFingerprints returns the sorted set of SHA-256 fingerprints for the first
// 16 distinct certificates in a PEM bundle. Invalid and non-certificate blocks
// are ignored.
func CAFingerprints(bundle []byte) []string {
	fingerprints := []string{}
	for len(fingerprints) < 16 {
		block, rest := pem.Decode(bundle)
		if block == nil {
			break
		}
		bundle = rest
		if block.Type != "CERTIFICATE" || len(block.Headers) != 0 {
			continue
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			continue
		}
		fingerprint := fmt.Sprintf("sha256:%x", sha256.Sum256(block.Bytes))
		if !slices.Contains(fingerprints, fingerprint) {
			fingerprints = append(fingerprints, fingerprint)
		}
	}
	slices.Sort(fingerprints)
	return fingerprints
}
