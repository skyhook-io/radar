package mcp

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/readreason"
)

func testTLSSecret(t *testing.T, namespace, name string, notAfter time.Time) *corev1.Secret {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(0x42),
		Subject:      pkix.Name{CommonName: name + ".example.com"},
		DNSNames:     []string{name + ".example.com"},
		NotBefore:    time.Now().Add(-48 * time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create cert: %v", err)
	}
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("TLS-PRIVATE-KEY-SENTINEL")})
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace},
		Type:       corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey:       certPEM,
			corev1.TLSPrivateKeyKey: keyPEM,
		},
	}
}

func TestGetResource_TLSSecretIncludesCertificateInfo(t *testing.T) {
	tlsSecret := testTLSSecret(t, "alpha", "gateway-tls", time.Now().Add(-2*time.Hour))
	opaqueSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "app-env", Namespace: "alpha"},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{"password": []byte("OPAQUE-PASSWORD-SENTINEL")},
	}
	cs := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "alpha"}},
		tlsSecret,
		opaqueSecret,
	)
	if err := k8s.InitTestResourceCache(cs); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	// Default context=basic wraps resource in {resource, resourceContext}.
	res, _, err := handleGetResource(context.Background(), nil, getResourceInput{
		Kind: "Secret", Namespace: "alpha", Name: "gateway-tls",
	})
	if err != nil {
		t.Fatalf("get_resource(Secret): %v", err)
	}
	text := extractText(t, res)
	if strings.Contains(text, "SENTINEL") || strings.Contains(text, "-----BEGIN") {
		t.Fatalf("secret key material leaked: %s", text)
	}
	var wrapped map[string]any
	if err := json.Unmarshal([]byte(text), &wrapped); err != nil {
		t.Fatalf("unmarshal wrapped: %v", err)
	}
	resource := wrapped["resource"].(map[string]any)
	certInfo := resource["certificateInfo"].(map[string]any)
	leaf := certInfo["certificates"].([]any)[0].(map[string]any)
	if leaf["subject"] != "gateway-tls.example.com" || leaf["expired"] != true {
		t.Fatalf("unexpected leaf cert metadata: %#v", leaf)
	}

	// context=none returns bare resource with certificateInfo directly on it.
	bareRes, _, err := handleGetResource(context.Background(), nil, getResourceInput{
		Kind: "Secret", Namespace: "alpha", Name: "gateway-tls", Context: "none",
	})
	if err != nil {
		t.Fatalf("get_resource(Secret, context=none): %v", err)
	}
	bareText := extractText(t, bareRes)
	if strings.Contains(bareText, "SENTINEL") {
		t.Fatalf("secret key material leaked in context=none: %s", bareText)
	}
	var bare map[string]any
	if err := json.Unmarshal([]byte(bareText), &bare); err != nil {
		t.Fatalf("unmarshal bare: %v", err)
	}
	if bare["kind"] != "Secret" || bare["certificateInfo"] == nil {
		t.Fatalf("expected bare Secret with certificateInfo, got: %s", bareText)
	}

	// Opaque Secret must remain value-free and carry no certificateInfo.
	opaqueRes, _, err := handleGetResource(context.Background(), nil, getResourceInput{
		Kind: "Secret", Namespace: "alpha", Name: "app-env", Context: "none",
	})
	if err != nil {
		t.Fatalf("get_resource(Opaque Secret): %v", err)
	}
	opaqueText := extractText(t, opaqueRes)
	if strings.Contains(opaqueText, "SENTINEL") || strings.Contains(opaqueText, "certificateInfo") {
		t.Fatalf("opaque secret leaked value or unexpected certificateInfo: %s", opaqueText)
	}
}

func TestGetResource_TLSSecretLiveReadAndRBAC(t *testing.T) {
	tlsSecret := testTLSSecret(t, "alpha", "live-tls", time.Now().Add(72*time.Hour))
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tlsSecret)
	}))
	t.Cleanup(srv.Close)
	prevCfg := k8s.SetTestConfig(&rest.Config{Host: srv.URL})
	t.Cleanup(func() { k8s.SetTestConfig(prevCfg) })
	useMCPUncollectedSecrets(t)

	allowedCtx := secretReaderContext(t, "alice", nil, []string{"alpha"}, "alpha")
	res, _, err := handleGetResource(allowedCtx, nil, getResourceInput{
		Kind: "Secret", Namespace: "alpha", Name: "live-tls", Context: "none",
	})
	if err != nil {
		t.Fatalf("live get_resource(TLS Secret): %v", err)
	}
	text := extractText(t, res)
	if strings.Contains(text, "SENTINEL") || strings.Contains(text, "-----BEGIN") {
		t.Fatalf("live secret leaked private material: %s", text)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(text), &got); err != nil {
		t.Fatalf("unmarshal live secret: %v", err)
	}
	certInfo, ok := got["certificateInfo"].(map[string]any)
	if !ok {
		t.Fatalf("expected certificateInfo on live TLS Secret, got: %s", text)
	}
	leaf := certInfo["certificates"].([]any)[0].(map[string]any)
	if leaf["subject"] != "live-tls.example.com" {
		t.Fatalf("unexpected live leaf subject: %#v", leaf)
	}

	// Denied caller must be rejected by RBAC before any cert metadata is returned.
	deniedCtx := secretReaderContext(t, "bob", nil, []string{"alpha"})
	if _, _, err := handleGetResource(deniedCtx, nil, getResourceInput{
		Kind: "Secret", Namespace: "alpha", Name: "live-tls",
	}); readErrorCode(t, err) != readreason.UserForbidden {
		t.Fatalf("expected user_forbidden for denied caller, got %v", err)
	}
}

func TestGetResource_TLSSecretRespectsConstrainedImpersonationCeiling(t *testing.T) {
	tlsSecret := testTLSSecret(t, "alpha", "ceiling-tls", time.Now().Add(48*time.Hour))
	cs := fake.NewClientset(
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "alpha"}},
		tlsSecret,
	)
	if err := k8s.InitTestResourceCache(cs); err != nil {
		t.Fatalf("InitTestResourceCache: %v", err)
	}
	t.Cleanup(k8s.ResetTestState)

	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })

	// alice's own RBAC allows get secrets in alpha, while Radar's constrained
	// impersonation ceiling denies secrets (no ceiling grant on fake client).
	ctx := secretReaderContext(t, "alice", nil, []string{"alpha"}, "alpha")
	res, _, err := handleGetResource(ctx, nil, getResourceInput{
		Kind: "Secret", Namespace: "alpha", Name: "ceiling-tls", Context: "none",
	})
	if err != nil {
		t.Fatalf("get_resource under denied ceiling: %v", err)
	}
	text := extractText(t, res)
	if strings.Contains(text, "certificateInfo") || strings.Contains(text, "SENTINEL") {
		t.Fatalf("ceiling-denied cached Secret must omit certificateInfo: %s", text)
	}
}
