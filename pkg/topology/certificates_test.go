package topology

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/health"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func genTLSSecret(t *testing.T, namespace, name string, daysFromNow int) *corev1.Secret {
	t.Helper()
	priv, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("genkey: %v", err)
	}
	tpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(time.Duration(daysFromNow) * 24 * time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tpl, tpl, &priv.PublicKey, priv)
	if err != nil {
		t.Fatalf("createcert: %v", err)
	}
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{"tls.crt": pemBytes},
	}
}

func TestGetCertificateExpiryIncludesSealedSecretsKey(t *testing.T) {
	secret := genTLSSecret(t, "app", "sealed-key", 15)
	secret.Labels = map[string]string{"sealedsecrets.bitnami.com/sealed-secrets-key": "active"}
	got, err := GetCertificateExpiry(&mockProvider{secrets: []*corev1.Secret{secret}}, nil, health.CertificateExpiryPolicy{})
	if err != nil || got["app/sealed-key"].Expiry == "" {
		t.Fatalf("sealed key expiry missing: %v, %v", got, err)
	}
}

func TestGetCertificateExpiry_NamespaceFiltering(t *testing.T) {
	prov := &mockProvider{
		secrets: []*corev1.Secret{
			genTLSSecret(t, "ns-a", "cert-a-expired", -7),
			genTLSSecret(t, "ns-b", "cert-b-warning", 15),
			genTLSSecret(t, "ns-c", "cert-c-healthy", 200),
		},
	}

	cases := []struct {
		name       string
		namespaces []string
		want       []string
	}{
		{
			name:       "nil namespaces returns every TLS secret",
			namespaces: nil,
			want:       []string{"ns-a/cert-a-expired", "ns-b/cert-b-warning", "ns-c/cert-c-healthy"},
		},
		{
			// Empty (non-nil) slice means "no namespaces selected", NOT
			// "all". Pin so a refactor of MatchesNamespace doesn't
			// silently flip the meaning.
			name:       "empty slice matches no namespaces",
			namespaces: []string{},
			want:       []string{},
		},
		{
			name:       "single namespace filters to that namespace only",
			namespaces: []string{"ns-a"},
			want:       []string{"ns-a/cert-a-expired"},
		},
		{
			name:       "multi-namespace selection returns ONLY those namespaces",
			namespaces: []string{"ns-a", "ns-b"},
			want:       []string{"ns-a/cert-a-expired", "ns-b/cert-b-warning"},
		},
		{
			name:       "namespace with no TLS secrets returns empty",
			namespaces: []string{"ns-d"},
			want:       []string{},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := GetCertificateExpiry(prov, tc.namespaces, health.CertificateExpiryPolicy{})
			if err != nil {
				t.Fatalf("GetCertificateExpiry: %v", err)
			}
			if len(got) != len(tc.want) {
				t.Fatalf("got %d entries, want %d (%v vs %v)", len(got), len(tc.want), keys(got), tc.want)
			}
			for _, k := range tc.want {
				if _, ok := got[k]; !ok {
					t.Errorf("missing key %q in result %v", k, keys(got))
				}
			}
		})
	}
}

func TestGetCertificateExpirySkipsUnreadableServingCertificate(t *testing.T) {
	secret := genTLSSecret(t, "demo", "gateway", 120)
	broken := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("invalid DER")})
	secret.Data[corev1.TLSCertKey] = append(broken, secret.Data[corev1.TLSCertKey]...)
	got, err := GetCertificateExpiry(&mockProvider{secrets: []*corev1.Secret{secret}}, nil, health.CertificateExpiryPolicy{})
	if err != nil || len(got) != 0 {
		t.Fatalf("unexpected serving certificate expiry: %v, %v", got, err)
	}
}

func TestGetCertificateExpiry_ExpiredFlag(t *testing.T) {
	prov := &mockProvider{
		secrets: []*corev1.Secret{
			genTLSSecret(t, "ns", "expired", -1),
			genTLSSecret(t, "ns", "valid", 10),
		},
	}
	got, err := GetCertificateExpiry(prov, nil, health.CertificateExpiryPolicy{})
	if err != nil {
		t.Fatalf("err: %v", err)
	}
	if !got["ns/expired"].Expired {
		t.Errorf("expected ns/expired.Expired=true, got %+v", got["ns/expired"])
	}
	if got["ns/valid"].Expired {
		t.Errorf("expected ns/valid.Expired=false, got %+v", got["ns/valid"])
	}
}

func keys(m map[string]CertExpiry) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestSecretCertificateBundlePEMBoundaries(t *testing.T) {
	cert := string(genTLSSecret(t, "demo", "leaf", 30).Data[corev1.TLSCertKey])
	for _, tc := range []struct {
		name, data string
		count      int
		leaf       bool
	}{
		{"normal", cert, 1, true},
		{"comment", "# expected marker: -----BEGIN CERTIFICATE-----\n" + cert, 1, true},
		{"unterminated", "-----BEGIN CERTIFICATE-----\nmissing\n" + cert, 1, false},
		{"inline begin", "example: " + cert, 0, false},
		{"invalid end", strings.TrimSpace(cert) + "trailing junk\n", 0, false},
		{"CRLF", strings.ReplaceAll(cert, "\n", "\r\n"), 1, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			chain, leaf := parseCertificateBundle([]byte(tc.data))
			if len(chain) != tc.count || leaf != tc.leaf {
				t.Fatalf("got %d certificates, leaf %v; want %d, %v", len(chain), leaf, tc.count, tc.leaf)
			}
		})
	}
}
