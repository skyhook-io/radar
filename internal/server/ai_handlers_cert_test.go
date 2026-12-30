package server

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
)

func TestAIGetResource_TLSSecretIncludesCertificateInfo_ListDoesNot(t *testing.T) {
	https := httptest.NewTLSServer(nil)
	t.Cleanup(https.Close)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: https.Certificate().Raw})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("AI-PRIVATE-KEY-SENTINEL")})

	tlsSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "api-tls", Namespace: "default"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM},
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
	useTestResourceCache(t, fake.NewClientset(ns, tlsSecret))

	// Single-object AI GET includes certificateInfo without leaking tls.key.
	resp := get(t, "/api/ai/resources/secret/default/api-tls?context=none")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("GET single AI secret status = %d, want 200", resp.StatusCode)
	}
	var single map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&single); err != nil {
		t.Fatalf("decode single: %v", err)
	}
	singleBytes, _ := json.Marshal(single)
	if strings.Contains(string(singleBytes), "SENTINEL") || strings.Contains(string(singleBytes), "-----BEGIN") {
		t.Fatalf("private key material leaked: %s", singleBytes)
	}
	certInfo, ok := single["certificateInfo"].(map[string]any)
	if !ok || len(certInfo["certificates"].([]any)) != 1 {
		t.Fatalf("expected certificateInfo on single AI GET, got: %s", singleBytes)
	}

	// Bulk AI list at verbosity=detail must NOT parse/attach certificateInfo.
	listResp := get(t, "/api/ai/resources/secrets?namespace=default&verbosity=detail")
	defer listResp.Body.Close()
	if listResp.StatusCode != http.StatusOK {
		t.Fatalf("GET list AI secrets status = %d, want 200", listResp.StatusCode)
	}
	var listBody []any
	if err := json.NewDecoder(listResp.Body).Decode(&listBody); err != nil {
		t.Fatalf("decode list: %v", err)
	}
	if len(listBody) != 1 {
		t.Fatalf("expected 1 secret row, got %d", len(listBody))
	}
	listBytes, _ := json.Marshal(listBody)
	if strings.Contains(string(listBytes), "certificateInfo") || strings.Contains(string(listBytes), "SENTINEL") {
		t.Fatalf("AI list endpoint must not attach certificateInfo or leak secrets: %s", listBytes)
	}
}

func TestAIGetResource_TLSSecretRespectsConstrainedImpersonationCeiling(t *testing.T) {
	https := httptest.NewTLSServer(nil)
	t.Cleanup(https.Close)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: https.Certificate().Raw})
	keyPEM := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte("CEILING-KEY-SENTINEL")})

	env := newAuthTestServer(t)
	tlsSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "ceiling-tls", Namespace: "default"},
		Type:       corev1.SecretTypeTLS,
		Data:       map[string][]byte{corev1.TLSCertKey: certPEM, corev1.TLSPrivateKeyKey: keyPEM},
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
	useTestResourceCache(t, fake.NewClientset(ns, tlsSecret))

	setConstrainedImpersonation(t)
	perms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
	perms.SetCanI("get", "", "secrets", "default", true)
	env.srv.seedUserPerms("alice", nil, perms)

	resp := env.authGet(t, "/api/ai/resources/secret/default/ceiling-tls?context=none", "alice", "")
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("status = %d, want 200", resp.StatusCode)
	}
	var body map[string]any
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		t.Fatalf("decode: %v", err)
	}
	raw, _ := json.Marshal(body)
	if strings.Contains(string(raw), "certificateInfo") || strings.Contains(string(raw), "SENTINEL") {
		t.Fatalf("ceiling-denied AI GET must omit certificateInfo: %s", raw)
	}
}
