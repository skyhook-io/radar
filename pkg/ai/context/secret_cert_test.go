package context

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net"
	"net/url"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func makeTestCertPEM(t *testing.T, tmpl *x509.Certificate) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
}

func TestAttachSecretCertificateInfo_ValidChainAndNoSecretsLeaked(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	leafPEM := makeTestCertPEM(t, &x509.Certificate{
		SerialNumber: big.NewInt(0x1a2b3c),
		Subject:      pkix.Name{CommonName: "api.example.com", Organization: []string{"Example Org"}},
		DNSNames:     []string{"api.example.com", "www.example.com"},
		IPAddresses:  []net.IP{net.ParseIP("10.0.0.1")},
		NotBefore:    now.Add(-24 * time.Hour),
		NotAfter:     now.Add(10 * 24 * time.Hour),
	})
	caPEM := makeTestCertPEM(t, &x509.Certificate{
		SerialNumber: big.NewInt(0x99),
		Subject:      pkix.Name{CommonName: "Example Root CA"},
		NotBefore:    now.Add(-365 * 24 * time.Hour),
		NotAfter:     now.Add(365 * 24 * time.Hour),
		IsCA:         true,
	})
	privateKeyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("SUPER-PRIVATE-KEY-SENTINEL")})

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "web-tls", Namespace: "default"},
		Type:       corev1.SecretTypeTLS,
		Data: map[string][]byte{
			// Put a private key block before the cert to prove non-CERTIFICATE blocks are ignored.
			corev1.TLSCertKey:       append(append(append([]byte{}, privateKeyPEM...), leafPEM...), caPEM...),
			corev1.TLSPrivateKeyKey: privateKeyPEM,
			"extra":                 []byte("EXTRA-PASSWORD-SENTINEL"),
		},
		StringData: map[string]string{
			"inline": "STRINGDATA-SENTINEL",
		},
	}

	detail := minifySecretDetail(secret)
	attachSecretCertificateInfoAt(detail, secret, now)

	raw, err := json.Marshal(detail)
	if err != nil {
		t.Fatalf("marshal detail: %v", err)
	}
	text := string(raw)
	for _, forbidden := range []string{"SENTINEL", "PRIVATE KEY", "-----BEGIN", "selfSigned"} {
		if strings.Contains(text, forbidden) {
			t.Fatalf("output must not contain %q: %s", forbidden, text)
		}
	}

	certInfo, ok := detail["certificateInfo"].(map[string]any)
	if !ok {
		t.Fatalf("expected certificateInfo map, got %T (%v)", detail["certificateInfo"], detail["certificateInfo"])
	}
	certs, ok := certInfo["certificates"].([]any)
	if !ok || len(certs) != 2 {
		t.Fatalf("expected 2 certificates in chain, got %#v", certInfo["certificates"])
	}
	leaf := certs[0].(map[string]any)
	if leaf["subject"] != "api.example.com" {
		t.Errorf("subject = %v, want api.example.com", leaf["subject"])
	}
	if leaf["serialNumber"] != "1A2B3C" {
		t.Errorf("serialNumber = %v, want 1A2B3C", leaf["serialNumber"])
	}
	if leaf["keyType"] != "EC P-256" {
		t.Errorf("keyType = %v, want EC P-256", leaf["keyType"])
	}
	if leaf["daysLeft"] != float64(10) {
		t.Errorf("daysLeft = %v, want 10", leaf["daysLeft"])
	}
	if _, hasExpired := leaf["expired"]; hasExpired {
		t.Errorf("non-expired cert should omit expired, got %v", leaf["expired"])
	}
	sans := leaf["sans"].([]any)
	if len(sans) != 3 || sans[0] != "api.example.com" || sans[2] != "10.0.0.1" {
		t.Errorf("unexpected sans: %#v", sans)
	}
	if _, truncated := certInfo["truncated"]; truncated {
		t.Errorf("unexpected truncated flag on small valid chain: %#v", certInfo)
	}
}

func TestAttachSecretCertificateInfo_ExpiredAndErrors(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	expiredPEM := makeTestCertPEM(t, &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "expired.example.com"},
		NotBefore:    now.Add(-48 * time.Hour),
		NotAfter:     now.Add(-25 * time.Hour),
	})
	validCAPEM := makeTestCertPEM(t, &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "Valid CA"},
		NotBefore:    now.Add(-24 * time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
	})
	brokenCertPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("CORRUPT-ASN1-SENTINEL")})

	t.Run("expired leaf", func(t *testing.T) {
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "exp", Namespace: "default"},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{corev1.TLSCertKey: expiredPEM},
		}
		detail := minifySecretDetail(secret)
		attachSecretCertificateInfoAt(detail, secret, now)
		certInfo := detail["certificateInfo"].(map[string]any)
		leaf := certInfo["certificates"].([]any)[0].(map[string]any)
		if leaf["expired"] != true {
			t.Fatalf("expected expired=true, got %#v", leaf)
		}
		if leaf["daysLeft"] != float64(-2) {
			t.Fatalf("expected daysLeft=-2, got %#v", leaf["daysLeft"])
		}
	})

	cases := []struct {
		name      string
		data      map[string][]byte
		wantError string
	}{
		{"missing tls.crt", map[string][]byte{corev1.TLSPrivateKeyKey: []byte("KEY-SENTINEL")}, "tls.crt key is missing"},
		{"empty tls.crt", map[string][]byte{corev1.TLSCertKey: nil}, "tls.crt is empty"},
		{"malformed first cert does not promote CA", map[string][]byte{corev1.TLSCertKey: append(append([]byte{}, brokenCertPEM...), validCAPEM...)}, "tls.crt does not start with a valid X.509 PEM certificate"},
		{"oversized garbage before cert", map[string][]byte{corev1.TLSCertKey: append([]byte(strings.Repeat("x", maxSecretCertInputBytes+10)), validCAPEM...)}, "tls.crt exceeds inspection size limit"},
		{"oversized input starting with malformed cert", map[string][]byte{corev1.TLSCertKey: append(append([]byte{}, brokenCertPEM...), []byte(strings.Repeat("y", maxSecretCertInputBytes))...)}, "tls.crt does not start with a valid X.509 PEM certificate"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "s", Namespace: "default"},
				Type:       corev1.SecretTypeTLS,
				Data:       tc.data,
			}
			detail := minifySecretDetail(secret)
			attachSecretCertificateInfoAt(detail, secret, now)
			raw, _ := json.Marshal(detail)
			if strings.Contains(string(raw), "SENTINEL") {
				t.Fatalf("sentinel leaked: %s", raw)
			}
			certInfo := detail["certificateInfo"].(map[string]any)
			if certInfo["error"] != tc.wantError {
				t.Fatalf("error = %q, want %q (full: %#v)", certInfo["error"], tc.wantError, certInfo)
			}
			if _, hasCerts := certInfo["certificates"]; hasCerts {
				t.Fatalf("errored tls.crt must not emit certificates: %#v", certInfo)
			}
		})
	}
}

func TestAttachSecretCertificateInfo_SkipsNonTLSSecrets(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	certPEM := makeTestCertPEM(t, &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "opaque.example.com"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(time.Hour),
	})
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "bundle", Namespace: "default"},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{"tls.crt": certPEM, "ca.crt": certPEM, "password": []byte("PW-SENTINEL")},
	}
	detail := minifySecretDetail(secret)
	attachSecretCertificateInfoAt(detail, secret, now)
	if _, exists := detail["certificateInfo"]; exists {
		t.Fatalf("non-TLS Secret must not receive certificateInfo: %#v", detail)
	}
}

func TestAttachSecretCertificateInfo_EnforcesCapsAndJSONBudget(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// Build a leaf with >256-byte multi-byte UTF-8 CN, 30 long SANs, and 8 orgs,
	// plus 6 additional chain certs to hit chain, SAN, org, string, and 4 KiB caps.
	longCN := strings.Repeat("é", 160) // 320 UTF-8 bytes
	sans := make([]string, 30)
	for i := range sans {
		sans[i] = fmt.Sprintf("svc-%02d-%s.example.com", i, strings.Repeat("a", 260))
	}
	orgs := make([]string, 8)
	for i := range orgs {
		orgs[i] = fmt.Sprintf("org-%02d-%s", i, strings.Repeat("b", 260))
	}
	leafPEM := makeTestCertPEM(t, &x509.Certificate{
		SerialNumber: big.NewInt(10),
		Subject:      pkix.Name{CommonName: longCN, Organization: orgs},
		DNSNames:     sans,
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
	})
	chain := append([]byte{}, leafPEM...)
	for i := range 6 {
		chain = append(chain, makeTestCertPEM(t, &x509.Certificate{
			SerialNumber: big.NewInt(int64(20 + i)),
			Subject:      pkix.Name{CommonName: fmt.Sprintf("ca-%d", i)},
			NotBefore:    now.Add(-time.Hour),
			NotAfter:     now.Add(24 * time.Hour),
		})...)
	}

	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "big-tls", Namespace: "default"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{corev1.TLSCertKey: chain},
	}
	detail := minifySecretDetail(secret)
	attachSecretCertificateInfoAt(detail, secret, now)

	certInfo := detail["certificateInfo"].(map[string]any)
	serialized, err := json.Marshal(certInfo)
	if err != nil {
		t.Fatalf("marshal certificateInfo: %v", err)
	}
	if len(serialized) > maxSecretCertInfoBytes {
		t.Fatalf("certificateInfo serialized size %d exceeds budget %d", len(serialized), maxSecretCertInfoBytes)
	}
	if certInfo["truncated"] != true {
		t.Fatalf("expected truncated=true, got %#v", certInfo)
	}
	certs := certInfo["certificates"].([]any)
	if len(certs) < 1 || len(certs) > maxSecretCertChainLen {
		t.Fatalf("unexpected cert count %d", len(certs))
	}
	leaf := certs[0].(map[string]any)
	subject := leaf["subject"].(string)
	if len(subject) > maxSecretCertStringBytes || !utf8.ValidString(subject) {
		t.Fatalf("subject cap violated: len=%d validUTF8=%v", len(subject), utf8.ValidString(subject))
	}
	if omitted, _ := leaf["sansOmitted"].(float64); omitted <= 0 {
		t.Fatalf("expected sansOmitted > 0, got %#v", leaf["sansOmitted"])
	}
}

func TestAttachSecretCertificateInfo_SPIFFEURIAndEmailSANs(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	spiffeURI, err := url.Parse("spiffe://cluster.local/ns/shop/sa/checkout")
	if err != nil {
		t.Fatal(err)
	}
	credURI, err := url.Parse("https://alice:secret-pass@example.test/workload?token=secret-tok#frag")
	if err != nil {
		t.Fatal(err)
	}
	sipURI, err := url.Parse("sip:bob:sip-secret@example.test")
	if err != nil {
		t.Fatal(err)
	}
	certPEM := makeTestCertPEM(t, &x509.Certificate{
		SerialNumber:   big.NewInt(7),
		URIs:           []*url.URL{spiffeURI, credURI, sipURI},
		EmailAddresses: []string{"ops@example.com"},
		NotBefore:      now.Add(-time.Hour),
		NotAfter:       now.Add(24 * time.Hour),
	})
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "spiffe-tls", Namespace: "shop"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{corev1.TLSCertKey: certPEM},
	}
	detail := minifySecretDetail(secret)
	attachSecretCertificateInfoAt(detail, secret, now)

	raw, _ := json.Marshal(detail)
	for _, forbidden := range []string{"secret-pass", "secret-tok", "#frag", "alice", "sip-secret", "bob"} {
		if strings.Contains(string(raw), forbidden) {
			t.Fatalf("URI SAN leaked %q: %s", forbidden, raw)
		}
	}
	certInfo := detail["certificateInfo"].(map[string]any)
	leaf := certInfo["certificates"].([]any)[0].(map[string]any)
	sans := leaf["sans"].([]any)
	if len(sans) != 3 || sans[0] != "spiffe://cluster.local/ns/shop/sa/checkout" || sans[1] != "https://example.test/workload" || sans[2] != "ops@example.com" {
		t.Fatalf("expected sanitized URI and email SANs, got %#v", sans)
	}
	if leaf["sansOmitted"] != float64(1) {
		t.Fatalf("expected sansOmitted=1 for omitted opaque SIP URI, got %#v", leaf["sansOmitted"])
	}
}

func TestAttachSecretCertificateInfo_OversizedSerialStaysUnderBudget(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	bigSerial := new(big.Int).SetBytes(append([]byte{0x01}, make([]byte, 4095)...))
	certPEM := makeTestCertPEM(t, &x509.Certificate{
		SerialNumber: bigSerial,
		Subject:      pkix.Name{CommonName: "huge-serial.example.com"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
	})
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "big-serial", Namespace: "default"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{corev1.TLSCertKey: certPEM},
	}
	detail := minifySecretDetail(secret)
	attachSecretCertificateInfoAt(detail, secret, now)

	certInfo := detail["certificateInfo"].(map[string]any)
	serialized, err := json.Marshal(certInfo)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if len(serialized) > maxSecretCertInfoBytes {
		t.Fatalf("serialized certificateInfo = %d bytes, exceeds budget %d", len(serialized), maxSecretCertInfoBytes)
	}
	if certInfo["truncated"] != true {
		t.Fatalf("expected truncated=true for oversized serial, got %#v", certInfo)
	}
	leaf := certInfo["certificates"].([]any)[0].(map[string]any)
	if serial, _ := leaf["serialNumber"].(string); len(serial) > maxSecretCertStringBytes {
		t.Fatalf("serialNumber len=%d exceeds %d", len(serial), maxSecretCertStringBytes)
	}
}

func TestAttachSecretCertificateInfo_ReportsMalformedIntermediateAndUnterminatedBlock(t *testing.T) {
	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	leafPEM := makeTestCertPEM(t, &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "leaf.example.com"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
	})
	rootPEM := makeTestCertPEM(t, &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: "Root CA"},
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		IsCA:         true,
	})
	brokenPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("BAD-INTERMEDIATE")})

	t.Run("malformed intermediate", func(t *testing.T) {
		bundle := append(append(append([]byte{}, leafPEM...), brokenPEM...), rootPEM...)
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "bad-mid", Namespace: "default"},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{corev1.TLSCertKey: bundle},
		}
		detail := minifySecretDetail(secret)
		attachSecretCertificateInfoAt(detail, secret, now)

		certInfo := detail["certificateInfo"].(map[string]any)
		certs := certInfo["certificates"].([]any)
		if len(certs) != 2 {
			t.Fatalf("expected leaf and root preserved, got %#v", certs)
		}
		if certInfo["unreadableBlocks"] != float64(1) {
			t.Fatalf("expected unreadableBlocks=1, got %#v", certInfo)
		}
	})

	t.Run("unterminated trailing block", func(t *testing.T) {
		bundle := append(append([]byte{}, leafPEM...), []byte("-----BEGIN CERTIFICATE-----\nAAAA\n")...)
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "unterm", Namespace: "default"},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{corev1.TLSCertKey: bundle},
		}
		detail := minifySecretDetail(secret)
		attachSecretCertificateInfoAt(detail, secret, now)

		certInfo := detail["certificateInfo"].(map[string]any)
		if certInfo["unreadableBlocks"] != float64(1) {
			t.Fatalf("expected unreadableBlocks=1 for unterminated trailing block, got %#v", certInfo)
		}
	})

	t.Run("malformed BEGIN line does not promote intermediate", func(t *testing.T) {
		for _, tc := range []struct {
			name     string
			replacer *strings.Replacer
		}{
			{"trailing comment", strings.NewReplacer("-----BEGIN CERTIFICATE-----\n", "-----BEGIN CERTIFICATE----- # comment\n")},
			{"missing dash", strings.NewReplacer("-----BEGIN CERTIFICATE-----\n", "-----BEGIN CERTIFICATE----\n")},
			{"deleted header", strings.NewReplacer("-----BEGIN CERTIFICATE-----\n", "")},
			{"extra space in both delimiters", strings.NewReplacer("BEGIN CERTIFICATE", "BEGIN  CERTIFICATE", "END CERTIFICATE", "END  CERTIFICATE")},
		} {
			badBegin := []byte(tc.replacer.Replace(string(leafPEM)))
			bundle := append(badBegin, rootPEM...)
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "bad-begin", Namespace: "default"},
				Type:       corev1.SecretTypeTLS,
				Data:       map[string][]byte{corev1.TLSCertKey: bundle},
			}
			detail := minifySecretDetail(secret)
			attachSecretCertificateInfoAt(detail, secret, now)

			certInfo := detail["certificateInfo"].(map[string]any)
			if certInfo["error"] != "tls.crt does not start with a valid X.509 PEM certificate" || certInfo["certificates"] != nil {
				t.Fatalf("malformed BEGIN (%s) promoted intermediate: %#v", tc.name, certInfo)
			}
		}
	})

	t.Run("damaged intermediate with intact footer counts once", func(t *testing.T) {
		brokenCA := []byte(strings.Replace(string(rootPEM), "-----BEGIN CERTIFICATE-----", "BEGIN CERTIFICATE", 1))
		bundle := append(append([]byte{}, leafPEM...), brokenCA...)
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "damaged-mid", Namespace: "default"},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{corev1.TLSCertKey: bundle},
		}
		detail := minifySecretDetail(secret)
		attachSecretCertificateInfoAt(detail, secret, now)

		certInfo := detail["certificateInfo"].(map[string]any)
		certs := certInfo["certificates"].([]any)
		if len(certs) != 1 || certInfo["unreadableBlocks"] != float64(1) {
			t.Fatalf("expected 1 cert and unreadableBlocks=1, got %#v", certInfo)
		}
	})

	t.Run("leading malformed non-cert PEM and nested block before leaf fail closed", func(t *testing.T) {
		cases := []struct {
			name   string
			bundle []byte
		}{
			{"invalid base64 private key before CA", append([]byte("-----BEGIN PRIVATE KEY-----\nnot!valid!base64!\n-----END PRIVATE KEY-----\n"), rootPEM...)},
			{"leaf wrapped inside FOO block before CA", append(append(append([]byte("-----BEGIN FOO-----\n"), leafPEM...), []byte("-----END FOO-----\n")...), rootPEM...)},
		}
		for _, tc := range cases {
			secret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "bad-leading", Namespace: "default"},
				Type:       corev1.SecretTypeTLS,
				Data:       map[string][]byte{corev1.TLSCertKey: tc.bundle},
			}
			detail := minifySecretDetail(secret)
			attachSecretCertificateInfoAt(detail, secret, now)
			certInfo := detail["certificateInfo"].(map[string]any)
			if certInfo["error"] != "tls.crt does not start with a valid X.509 PEM certificate" || certInfo["certificates"] != nil {
				t.Fatalf("%s promoted CA: %#v", tc.name, certInfo)
			}
		}
	})

	t.Run("two adjacent intermediates with damaged delimiters count twice", func(t *testing.T) {
		broken := []byte(strings.NewReplacer("BEGIN CERTIFICATE", "BEGIN  CERTIFICATE", "END CERTIFICATE", "END  CERTIFICATE").Replace(string(rootPEM)))
		bundle := append(append(append(append([]byte{}, leafPEM...), broken...), broken...), rootPEM...)
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "two-bad-mids", Namespace: "default"},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{corev1.TLSCertKey: bundle},
		}
		detail := minifySecretDetail(secret)
		attachSecretCertificateInfoAt(detail, secret, now)

		certInfo := detail["certificateInfo"].(map[string]any)
		certs := certInfo["certificates"].([]any)
		if len(certs) != 2 || certInfo["unreadableBlocks"] != float64(2) {
			t.Fatalf("expected 2 certs and unreadableBlocks=2, got %#v", certInfo)
		}
	})

	t.Run("non-cert block types containing END and PEM headers with END parse cleanly", func(t *testing.T) {
		friendlyKey := pem.EncodeToMemory(&pem.Block{
			Type:    "FRIENDLY KEY",
			Headers: map[string]string{"END Metadata": "value"},
			Bytes:   []byte("FRIENDLY-KEY-SENTINEL"),
		})
		certEndBlock := pem.EncodeToMemory(&pem.Block{
			Type:  "CERTIFICATE END",
			Bytes: []byte("BAD-CERT-END"),
		})
		bundle := append(append(append([]byte{}, friendlyKey...), leafPEM...), certEndBlock...)
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "friendly-key", Namespace: "default"},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{corev1.TLSCertKey: bundle},
		}
		detail := minifySecretDetail(secret)
		attachSecretCertificateInfoAt(detail, secret, now)

		raw, _ := json.Marshal(detail)
		if strings.Contains(string(raw), "SENTINEL") {
			t.Fatalf("private key sentinel leaked: %s", raw)
		}
		certInfo := detail["certificateInfo"].(map[string]any)
		certs := certInfo["certificates"].([]any)
		if len(certs) != 1 || certInfo["unreadableBlocks"] != float64(1) {
			t.Fatalf("expected 1 cert and unreadableBlocks=1, got %#v", certInfo)
		}
	})

	t.Run("64 KiB cutoff splitting END line does not accept invalid PEM", func(t *testing.T) {
		noNewline := strings.TrimSuffix(string(leafPEM), "\n")
		prefix := strings.Repeat(" ", maxSecretCertInputBytes-len(noNewline)-1) + "\n"
		cut := []byte(prefix + noNewline + " # invalid trailer\n")
		secret := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "split-end", Namespace: "default"},
			Type:       corev1.SecretTypeTLS,
			Data:       map[string][]byte{corev1.TLSCertKey: cut},
		}
		detail := minifySecretDetail(secret)
		attachSecretCertificateInfoAt(detail, secret, now)

		certInfo := detail["certificateInfo"].(map[string]any)
		if certInfo["error"] != "tls.crt exceeds inspection size limit" || certInfo["certificates"] != nil {
			t.Fatalf("cutoff accepted invalid split END line: %#v", certInfo)
		}
	})
}
