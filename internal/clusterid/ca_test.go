package clusterid

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"math/big"
	"slices"
	"testing"
	"time"
)

func TestCAFingerprints(t *testing.T) {
	publicKey, privateKey, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var certs [][]byte
	var fingerprints []string
	for i := int64(1); i <= 17; i++ {
		template := &x509.Certificate{
			SerialNumber:          big.NewInt(i),
			NotBefore:             time.Unix(0, 0),
			NotAfter:              time.Unix(3600, 0),
			IsCA:                  true,
			BasicConstraintsValid: true,
		}
		der, err := x509.CreateCertificate(rand.Reader, template, template, publicKey, privateKey)
		if err != nil {
			t.Fatal(err)
		}
		certs = append(certs, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
		fingerprints = append(fingerprints, fmt.Sprintf("sha256:%x", sha256.Sum256(der)))
	}
	other := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("ignore me")})
	invalid := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("invalid DER")})
	garbage := []byte("garbage\n-----BEGIN CERTIFICATE-----\nnot PEM\n")
	pair := slices.Clone(fingerprints[:2])
	slices.Sort(pair)
	for _, tc := range []struct {
		name   string
		bundle []byte
		want   []string
	}{
		{name: "multi-cert bundle", bundle: bytes.Join([][]byte{garbage, certs[0], other, invalid, certs[1], certs[0]}, nil), want: pair},
		{name: "reordered bundle", bundle: bytes.Join([][]byte{certs[1], certs[0]}, nil), want: pair},
		{name: "garbage only", bundle: bytes.Join([][]byte{garbage, other, invalid}, nil)},
		{name: "16 distinct certificates with a repeat", bundle: bytes.Join(append([][]byte{certs[0]}, certs[:16]...), nil), want: slices.Sorted(slices.Values(fingerprints[:16]))},
		{name: "more than 16 distinct certificates reports nothing", bundle: bytes.Join(certs, nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := CAFingerprints(tc.bundle); !slices.Equal(got, tc.want) {
				t.Fatalf("fingerprints = %v, want %v", got, tc.want)
			}
		})
	}
}
