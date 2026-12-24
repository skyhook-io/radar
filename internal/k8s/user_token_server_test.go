package k8s

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

func writeCAFile(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.crt")
	data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// otherCAFile writes a self-signed CA that signed nothing the tests serve.
// Every httptest TLS server shares one certificate, so another server's
// would not do.
func otherCAFile(t *testing.T) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "other CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "other-ca.crt")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func withUserTokenServer(t *testing.T, s *UserTokenServer) {
	t.Helper()
	SetUserTokenServer(s)
	t.Cleanup(func() { SetUserTokenServer(nil) })
}

// tokenProxy is a TLS server standing in for an OIDC proxy: it records the
// credentials each request carries and answers like an API server.
func tokenProxy(t *testing.T) (*httptest.Server, func() []recordedRequest) {
	t.Helper()
	var mu sync.Mutex
	var seen []recordedRequest
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, recordedRequest{method: r.Method, path: r.URL.Path, authorization: r.Header.Get("Authorization")})
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/selfsubjectreviews") {
			_, _ = w.Write([]byte(`{"kind":"SelfSubjectReview","apiVersion":"authentication.k8s.io/v1","status":{"userInfo":{"username":"oidc:alice","groups":["system:authenticated"]}}}`))
			return
		}
		_, _ = w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[]}`))
	}))
	t.Cleanup(srv.Close)
	return srv, func() []recordedRequest {
		mu.Lock()
		defer mu.Unlock()
		return append([]recordedRequest(nil), seen...)
	}
}

func TestParseUserTokenServer(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	t.Cleanup(srv.Close)
	ca := writeCAFile(t, srv)
	notPEM := filepath.Join(t.TempDir(), "empty.crt")
	if err := os.WriteFile(notPEM, []byte("not a certificate\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	if s, err := ParseUserTokenServer("", "", ""); s != nil || err != nil {
		t.Fatalf("unset = %+v, %v; want nil, nil", s, err)
	}
	s, err := ParseUserTokenServer(" https://oidc-proxy.auth.svc:443/ ", ca, " oidc-proxy.auth.svc ")
	if err != nil {
		t.Fatal(err)
	}
	if s.Host != "https://oidc-proxy.auth.svc:443" || s.ServerName != "oidc-proxy.auth.svc" || s.ca == nil {
		t.Fatalf("parsed = %+v", s)
	}
	if s, err := ParseUserTokenServer("https://proxy.example.com/k8s/clusters/c-1", "", ""); err != nil || s.Host != "https://proxy.example.com/k8s/clusters/c-1" || s.ca != nil {
		t.Fatalf("path prefix = %+v, %v", s, err)
	}

	for name, in := range map[string][3]string{
		"blank URL":                {"   ", "", ""},
		"CA without URL":           {"", ca, ""},
		"server name without URL":  {"", "", "proxy"},
		"plain http":               {"http://proxy.example.com", "", ""},
		"no scheme":                {"proxy.example.com:443", "", ""},
		"no host":                  {"https://", "", ""},
		"no host name":             {"https://:443", "", ""},
		"user info":                {"https://u:p@proxy.example.com", "", ""},
		"query":                    {"https://proxy.example.com?x=1", "", ""},
		"fragment":                 {"https://proxy.example.com#x", "", ""},
		"empty query":              {"https://proxy.example.com?", "", ""},
		"empty fragment":           {"https://proxy.example.com#", "", ""},
		"space in the path":        {"https://proxy.example.com/a b", "", ""},
		"tab in the path":          {"https://proxy.example.com/a\tb", "", ""},
		"control character":        {"https://proxy.example.com/\x7f", "", ""},
		"blank CA path":            {"https://proxy.example.com", "  ", ""},
		"missing CA file":          {"https://proxy.example.com", filepath.Join(t.TempDir(), "nope.crt"), ""},
		"CA file without PEM":      {"https://proxy.example.com", notPEM, ""},
		"blank server name":        {"https://proxy.example.com", "", " "},
		"server name with a path":  {"https://proxy.example.com", "", "proxy/x"},
		"server name with a space": {"https://proxy.example.com", "", "proxy example"},
	} {
		if s, err := ParseUserTokenServer(in[0], in[1], in[2]); err == nil {
			t.Errorf("%s: accepted as %+v, want an error", name, s)
		}
	}
}

func TestUserRESTConfig_TokenCallsGoToTheUserTokenServer(t *testing.T) {
	withCredentialMode(t, pkgauth.CredentialsUserToken)
	apiServer, apiSeen := recordingAPIServer(t, map[string]bool{"list pods": true})
	proxy, proxySeen := tokenProxy(t)
	s, err := ParseUserTokenServer(proxy.URL, writeCAFile(t, proxy), "")
	if err != nil {
		t.Fatal(err)
	}
	withUserTokenServer(t, s)
	base := &rest.Config{Host: apiServer.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}

	alice := &pkgauth.User{Username: "oidc:alice", Token: "alice-token"}
	if err := listPods(t, UserRESTConfig(base, alice)); err != nil {
		t.Fatalf("token user through the proxy: %v", err)
	}
	if got := proxySeen(); len(got) != 1 || got[0].authorization != "Bearer alice-token" || got[0].path != "/api/v1/namespaces/shop/pods" {
		t.Fatalf("proxy requests = %+v, want the list with only alice's token", got)
	}
	if got := apiSeen(); len(got) != 0 {
		t.Fatalf("token call reached the API server: %+v", got)
	}

	// Radar's own lane for background identities stays on the API server.
	system := &pkgauth.User{Username: "radar:system:alerts:o1", Groups: []string{"radar:system"}, System: true}
	if err := listPods(t, UserRESTConfig(base, system)); err != nil {
		t.Fatalf("system identity: %v", err)
	}
	for _, r := range apiSeen() {
		if r.authorization != "Bearer sa-token" {
			t.Fatalf("API server request = %+v, want the ServiceAccount token", r)
		}
	}
	if got := apiSeen(); len(got) != 2 {
		t.Fatalf("API server requests = %+v, want SAR then list", got)
	}
	if got := proxySeen(); len(got) != 1 {
		t.Fatalf("ServiceAccount call reached the proxy: %+v", got)
	}
}

func TestReviewUserToken_UsesTheUserTokenServer(t *testing.T) {
	apiServer, apiSeen := recordingAPIServer(t, nil)
	proxy, proxySeen := tokenProxy(t)
	s, err := ParseUserTokenServer(proxy.URL, writeCAFile(t, proxy), "")
	if err != nil {
		t.Fatal(err)
	}
	withUserTokenServer(t, s)
	swapGlobals(t, &rest.Config{Host: apiServer.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	token := "alice-review-through-proxy"
	t.Cleanup(func() {
		tokenReviewMu.Lock()
		delete(tokenReviewCache, sha256.Sum256([]byte(token)))
		tokenReviewMu.Unlock()
	})

	u, err := ReviewUserToken(context.Background(), token)
	if err != nil {
		t.Fatal(err)
	}
	if u.Username != "oidc:alice" {
		t.Fatalf("review = %+v", u)
	}
	if got := proxySeen(); len(got) != 1 || got[0].authorization != "Bearer "+token {
		t.Fatalf("proxy requests = %+v, want one review with only the token", got)
	}
	if got := apiSeen(); len(got) != 0 {
		t.Fatalf("review reached the API server: %+v", got)
	}
}

// A proxy whose certificate the configured CA didn't sign fails the call; it
// never falls back to the API server or the ServiceAccount.
func TestUserRESTConfig_UntrustedUserTokenServerFailsClosed(t *testing.T) {
	withCredentialMode(t, pkgauth.CredentialsUserToken)
	apiServer, apiSeen := recordingAPIServer(t, nil)
	proxy, proxySeen := tokenProxy(t)
	base := &rest.Config{Host: apiServer.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	alice := &pkgauth.User{Username: "oidc:alice", Token: "alice-token"}

	for name, s := range map[string]*UserTokenServer{
		"wrong CA":          mustParseUserTokenServer(t, proxy.URL, otherCAFile(t), ""),
		"system roots only": mustParseUserTokenServer(t, proxy.URL, "", ""),
		"wrong server name": mustParseUserTokenServer(t, proxy.URL, writeCAFile(t, proxy), "wrong.invalid"),
		"unreachable":       mustParseUserTokenServer(t, "https://127.0.0.1:1", writeCAFile(t, proxy), ""),
	} {
		withUserTokenServer(t, s)
		if err := listPods(t, UserRESTConfig(base, alice)); err == nil {
			t.Errorf("%s: list succeeded, want a connection error", name)
		}
	}
	if got := proxySeen(); len(got) != 0 {
		t.Fatalf("untrusted proxy got requests: %+v", got)
	}
	if got := apiSeen(); len(got) != 0 {
		t.Fatalf("failed token call fell back to the API server: %+v", got)
	}
}

func mustParseUserTokenServer(t *testing.T, rawURL, caFile, serverName string) *UserTokenServer {
	t.Helper()
	s, err := ParseUserTokenServer(rawURL, caFile, serverName)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

// A redirect from the proxy never carries the token anywhere else: not to
// plain http, not to another host.
func TestUserRESTConfig_UserTokenServerRedirectsCarryNoToken(t *testing.T) {
	withCredentialMode(t, pkgauth.CredentialsUserToken)
	var mu sync.Mutex
	var leaked []string
	record := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		leaked = append(leaked, r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"kind":"PodList","apiVersion":"v1","items":[]}`))
	})
	plain := httptest.NewServer(record)
	t.Cleanup(plain.Close)
	other := httptest.NewTLSServer(record)
	t.Cleanup(other.Close)

	for name, target := range map[string]string{"plain http": plain.URL, "another https host": strings.Replace(other.URL, "127.0.0.1", "localhost", 1)} {
		proxy := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, target+r.URL.Path, http.StatusFound)
		}))
		withUserTokenServer(t, mustParseUserTokenServer(t, proxy.URL, writeCAFile(t, proxy), ""))
		base := &rest.Config{Host: "https://api.invalid", BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
		err := listPods(t, UserRESTConfig(base, &pkgauth.User{Username: "oidc:alice", Token: "alice-token"}))
		proxy.Close()
		if err == nil || !strings.Contains(err.Error(), "only the user-token server") {
			t.Errorf("%s: err = %v, want the redirect refused", name, err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if len(leaked) != 0 {
		t.Fatalf("redirect reached another server: %v", leaked)
	}
}

// kubeletMount lays out a mounted ConfigMap or Secret key the way the
// kubelet does: path is a symlink to ..data/<name>, and ..data a symlink to a
// timestamped directory. update swaps ..data to a new directory atomically,
// as the kubelet does when the object changes, and remove drops the key until
// the next update.
func kubeletMount(t *testing.T, data []byte) (path string, update func([]byte), remove func()) {
	t.Helper()
	dir := t.TempDir()
	n := 0
	write := func(content []byte) {
		n++
		ts := filepath.Join(dir, fmt.Sprintf("..2026_12_18_%d", n))
		if err := os.Mkdir(ts, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(ts, "ca.crt"), content, 0o644); err != nil {
			t.Fatal(err)
		}
		tmp := filepath.Join(dir, "..data_tmp")
		if err := os.Symlink(filepath.Base(ts), tmp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, filepath.Join(dir, "..data")); err != nil {
			t.Fatal(err)
		}
		if n > 1 {
			if err := os.RemoveAll(filepath.Join(dir, fmt.Sprintf("..2026_12_18_%d", n-1))); err != nil {
				t.Fatal(err)
			}
		}
	}
	path = filepath.Join(dir, "ca.crt")
	update = func(content []byte) {
		write(content)
		if _, err := os.Lstat(path); err == nil {
			return
		}
		if err := os.Symlink(filepath.Join("..data", "ca.crt"), path); err != nil {
			t.Fatal(err)
		}
	}
	update(data)
	return path, update, func() {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
}

// A rotated CA file applies to the next call without a restart, and a CA
// file that stops holding a certificate fails every call instead of falling
// back to the system roots or the certificates it used to hold.
func TestUserRESTConfig_UserTokenServerCAFileReloads(t *testing.T) {
	withCredentialMode(t, pkgauth.CredentialsUserToken)
	apiServer, apiSeen := recordingAPIServer(t, nil)
	proxy, proxySeen := tokenProxy(t)
	proxyCA, err := os.ReadFile(writeCAFile(t, proxy))
	if err != nil {
		t.Fatal(err)
	}
	otherCA, err := os.ReadFile(otherCAFile(t))
	if err != nil {
		t.Fatal(err)
	}
	caPath, update, remove := kubeletMount(t, proxyCA)
	withUserTokenServer(t, mustParseUserTokenServer(t, proxy.URL, caPath, ""))
	base := &rest.Config{Host: apiServer.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	alice := &pkgauth.User{Username: "oidc:alice", Token: "alice-token"}

	if err := listPods(t, UserRESTConfig(base, alice)); err != nil {
		t.Fatalf("with the proxy's CA: %v", err)
	}
	update(otherCA)
	if err := listPods(t, UserRESTConfig(base, alice)); err == nil {
		t.Fatal("after the CA file changed to another CA, the call still trusted the old one")
	}
	remove()
	if err := listPods(t, UserRESTConfig(base, alice)); err == nil || !strings.Contains(err.Error(), "read the CA file") {
		t.Fatalf("with the CA file gone: %v, want the CA error", err)
	}
	update([]byte("not a certificate\n"))
	if err := listPods(t, UserRESTConfig(base, alice)); err == nil || !strings.Contains(err.Error(), "holds no PEM certificates") {
		t.Fatalf("with a CA file that holds no certificate: %v, want the CA error", err)
	}
	if got := proxySeen(); len(got) != 1 {
		t.Fatalf("proxy requests = %+v, want only the first call", got)
	}
	update(proxyCA)
	if err := listPods(t, UserRESTConfig(base, alice)); err != nil {
		t.Fatalf("after the CA file was fixed: %v", err)
	}
	if got := apiSeen(); len(got) != 0 {
		t.Fatalf("a token call fell back to the API server: %+v", got)
	}
}

// The user-token server fronts the cluster Radar started on, so switching
// to another context would show one cluster while people's calls reach
// another.
func TestUserTokenServerRefusesContextSwitch(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)
	restoreClientGlobals(t)
	path := writeKubeconfig(t, t.TempDir(), "config", "alpha", []kubeEntry{
		{ctxName: "alpha", userName: "ua", clusterName: "cluster-alpha"},
		{ctxName: "beta", userName: "ub", clusterName: "cluster-beta"},
	})
	if err := doInit(InitOptions{KubeconfigPath: path}); err != nil {
		t.Fatalf("doInit: %v", err)
	}
	withUserTokenServer(t, mustParseUserTokenServer(t, "https://oidc-proxy.example.com", "", ""))
	err := PerformContextSwitch("beta")
	if !errors.Is(err, ErrContextSwitchPreflight) || !errors.Is(err, ErrUserTokenServerPinsContext) {
		t.Fatalf("switch to another context = %v, want the user-token server refusal", err)
	}
	if GetContextName() != "alpha" {
		t.Fatalf("context = %q after a refused switch, want alpha", GetContextName())
	}
}

// A new file with the same size and time as the old one is still read: the
// kubelet writes each version to a new file.
func TestUserTokenCA_ReadsANewFileWithTheSameSizeAndTime(t *testing.T) {
	a, err := os.ReadFile(otherCAFile(t))
	if err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(otherCAFile(t))
	if err != nil {
		t.Fatal(err)
	}
	for len(a) < len(b) {
		a = append(a, '\n')
	}
	for len(b) < len(a) {
		b = append(b, '\n')
	}
	path, update, _ := kubeletMount(t, a)
	ca := &userTokenCA{path: path}
	if got, err := ca.load(); err != nil || string(got) != string(a) {
		t.Fatalf("first load = %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	update(b)
	if err := os.Chtimes(path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	if got, err := ca.load(); err != nil || string(got) != string(b) {
		t.Fatalf("after the swap, load returned the old file (err %v)", err)
	}
}

// Rewriting the current context to another API server and reconnecting under
// the same name is refused too: people's calls would still reach the cluster
// behind the user-token server while Radar read the new one.
func TestUserTokenServerRefusesAKubeconfigForAnotherServer(t *testing.T) {
	ResetTestState()
	t.Cleanup(ResetTestState)
	restoreClientGlobals(t)
	withUserTokenServer(t, mustParseUserTokenServer(t, "https://oidc-proxy.example.com", "", ""))
	path := writeKubeconfig(t, t.TempDir(), "config", "alpha", []kubeEntry{{ctxName: "alpha", userName: "ua", clusterName: "cluster-alpha"}})
	if err := doInit(InitOptions{KubeconfigPath: path}); err != nil {
		t.Fatalf("doInit: %v", err)
	}
	cfg, err := clientcmd.LoadFromFile(path)
	if err != nil {
		t.Fatal(err)
	}
	cfg.Clusters["cluster-alpha"].Server = "https://another-cluster"
	data, err := clientcmd.Write(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
	err = PerformContextSwitch("alpha")
	if !errors.Is(err, ErrContextSwitchPreflight) || !strings.Contains(err.Error(), "another API server") {
		t.Fatalf("reconnect to a rewritten server = %v, want a refusal", err)
	}
	if got := GetConfig().Host; got != "https://cluster-alpha" {
		t.Fatalf("serving config host = %q, want the startup server kept", got)
	}
}

// One client kept across a CA change (a long Helm operation builds one and
// makes many calls) follows the file too: it stops while the file holds
// another CA or none, and works again once the file is back.
func TestUserRESTConfig_ReusedClientFollowsTheCAFile(t *testing.T) {
	withCredentialMode(t, pkgauth.CredentialsUserToken)
	apiServer, apiSeen := recordingAPIServer(t, nil)
	proxy, proxySeen := tokenProxy(t)
	proxyCA, err := os.ReadFile(writeCAFile(t, proxy))
	if err != nil {
		t.Fatal(err)
	}
	otherCA, err := os.ReadFile(otherCAFile(t))
	if err != nil {
		t.Fatal(err)
	}
	caPath, update, remove := kubeletMount(t, proxyCA)
	withUserTokenServer(t, mustParseUserTokenServer(t, proxy.URL, caPath, ""))
	base := &rest.Config{Host: apiServer.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	client, err := kubernetes.NewForConfig(UserRESTConfig(base, &pkgauth.User{Username: "oidc:alice", Token: "alice-token"}))
	if err != nil {
		t.Fatal(err)
	}
	list := func() error {
		_, err := client.CoreV1().Pods("shop").List(context.Background(), metav1.ListOptions{})
		return err
	}

	if err := list(); err != nil {
		t.Fatalf("with the proxy's CA: %v", err)
	}
	update(otherCA)
	if err := list(); err == nil || !strings.Contains(err.Error(), "changed while it ran") {
		t.Fatalf("after the CA changed: %v, want the call stopped", err)
	}
	remove()
	if err := list(); err == nil || !strings.Contains(err.Error(), "read the CA file") {
		t.Fatalf("with the CA file gone: %v, want the CA error", err)
	}
	update(proxyCA)
	if err := list(); err != nil {
		t.Fatalf("with the proxy's CA back: %v", err)
	}
	if got := proxySeen(); len(got) != 2 {
		t.Fatalf("proxy requests = %d, want the two calls made with the proxy's CA", len(got))
	}
	if got := apiSeen(); len(got) != 0 {
		t.Fatalf("a token call fell back to the API server: %+v", got)
	}
}

// A user-token server may sit under a path. Namespace protection still reads
// each request under that path, so the proxy never sees a refused one.
func TestUserRESTConfig_NamespaceProtectionThroughAUserTokenServerPath(t *testing.T) {
	withCredentialMode(t, pkgauth.CredentialsUserToken)
	apiServer, _ := recordingAPIServer(t, map[string]bool{})
	t.Cleanup(SetTestBlockedNamespaces(apiServer.URL, "radar", BlockedNamespacesConfig{Enabled: true}))
	proxy, proxySeen := tokenProxy(t)
	for _, path := range []string{"", "/k8s/prod"} {
		s, err := ParseUserTokenServer(proxy.URL+path, writeCAFile(t, proxy), "")
		if err != nil {
			t.Fatal(err)
		}
		withUserTokenServer(t, s)
		base := &rest.Config{Host: apiServer.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
		client, err := kubernetes.NewForConfig(UserRESTConfig(base, &pkgauth.User{Username: "oidc:alice", Token: "alice-token"}))
		if err != nil {
			t.Fatal(err)
		}
		before := len(proxySeen())
		_, err = client.CoreV1().Secrets("radar").Get(context.Background(), "radar-cloud", metav1.GetOptions{})
		if !apierrors.IsForbidden(err) || !strings.Contains(err.Error(), "Blocked in Radar") {
			t.Errorf("server path %q: Secret read in radar = %v, want Blocked in Radar", path, err)
		}
		err = client.CoreV1().Pods("radar").Delete(context.Background(), "radar-0", metav1.DeleteOptions{})
		if !apierrors.IsForbidden(err) {
			t.Errorf("server path %q: Pod delete in radar = %v, want refused", path, err)
		}
		if got := proxySeen()[before:]; len(got) != 0 {
			t.Errorf("server path %q: refused requests reached the user-token server: %+v", path, got)
		}
	}
}
