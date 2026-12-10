package clusterid

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"slices"
)

// maxCAFingerprints bounds the set; the Hub accepts no more.
const maxCAFingerprints = 16

// CAFingerprints returns the sorted set of SHA-256 fingerprints of the distinct
// certificates in a PEM bundle. Invalid and non-certificate blocks are ignored.
// A bundle with more than 16 distinct certificates returns nil: any 16 of them
// would depend on the bundle's order, not on what the cluster trusts.
func CAFingerprints(bundle []byte) []string {
	fingerprints := []string{}
	for {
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
			if len(fingerprints) == maxCAFingerprints {
				return nil
			}
			fingerprints = append(fingerprints, fingerprint)
		}
	}
	slices.Sort(fingerprints)
	return fingerprints
}
