package k8s

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"
	clienttesting "k8s.io/client-go/testing"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// withFastCARefresh reads a CA Secret again on every call, so a test sees
// each change at once.
func withFastCARefresh(t *testing.T) {
	t.Helper()
	oldRefresh, oldRetry := caSecretRefresh, caSecretRetry
	caSecretRefresh, caSecretRetry = 0, 0
	t.Cleanup(func() { caSecretRefresh, caSecretRetry = oldRefresh, oldRetry })
}

func caSecret(namespace, name string, data map[string][]byte) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name}, Data: data}
}

func setCASecretData(t *testing.T, client kubernetes.Interface, data map[string][]byte) {
	t.Helper()
	if _, err := client.CoreV1().Secrets("workspace-a").Update(context.Background(), caSecret("workspace-a", "proxy-tls", data), metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
}

func TestUseCASecret_Validates(t *testing.T) {
	for name, in := range map[string][3]string{
		"no namespace":    {"", "proxy-tls", ""},
		"bad namespace":   {"Work Space", "proxy-tls", ""},
		"no name":         {"workspace-a", "", ""},
		"bad name":        {"workspace-a", "proxy tls", ""},
		"bad key":         {"workspace-a", "proxy-tls", "ca crt"},
		"namespace slash": {"a/b", "proxy-tls", ""},
	} {
		s := mustParseUserTokenServer(t, "https://proxy.example.com", "", "")
		if err := s.UseCASecret(in[0], in[1], in[2]); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	s := mustParseUserTokenServer(t, "https://proxy.example.com", "", "")
	if err := s.UseCASecret(" workspace-a ", " proxy-tls ", ""); err != nil {
		t.Fatal(err)
	}
	if got := *s.ca.secret; got != (caSecretRef{namespace: "workspace-a", name: "proxy-tls", key: "ca.crt"}) {
		t.Fatalf("parsed %+v", got)
	}
	if err := s.UseCASecret("workspace-a", "proxy-tls", ""); err == nil || !strings.Contains(err.Error(), "not both") {
		t.Fatalf("a second CA source: %v, want refused", err)
	}
}

// Radar reads the CA from a Secret in another namespace with its own client,
// trusts only that CA, follows changes, and fails closed while the Secret
// is missing or wrong.
func TestUserRESTConfig_UserTokenServerCASecret(t *testing.T) {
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
	client := fake.NewSimpleClientset(caSecret("workspace-a", "proxy-tls", map[string][]byte{"ca.crt": proxyCA}))
	withFastCARefresh(t)
	s := mustParseUserTokenServer(t, proxy.URL, "", "")
	if err := s.UseCASecret("workspace-a", "proxy-tls", ""); err != nil {
		t.Fatal(err)
	}
	withUserTokenServer(t, s)
	if err := s.ca.useClient(client); err != nil {
		t.Fatalf("startup check: %v", err)
	}
	base := &rest.Config{Host: apiServer.URL, BearerToken: "sa-token", ContentConfig: rest.ContentConfig{ContentType: "application/json"}}
	alice := &pkgauth.User{Username: "oidc:alice", Token: "alice-token"}

	if err := listPods(t, UserRESTConfig(base, alice)); err != nil {
		t.Fatalf("with the proxy's CA: %v", err)
	}
	setCASecretData(t, client, map[string][]byte{"ca.crt": otherCA})
	if err := listPods(t, UserRESTConfig(base, alice)); err == nil {
		t.Fatal("after the Secret changed to another CA, the call still trusted the old one")
	}
	setCASecretData(t, client, map[string][]byte{"other": proxyCA})
	if err := listPods(t, UserRESTConfig(base, alice)); err == nil || !strings.Contains(err.Error(), `has no key "ca.crt"`) {
		t.Fatalf("with the key gone: %v, want the CA error", err)
	}
	setCASecretData(t, client, map[string][]byte{"ca.crt": []byte("not a certificate\n")})
	if err := listPods(t, UserRESTConfig(base, alice)); err == nil || !strings.Contains(err.Error(), "holds no PEM certificates") {
		t.Fatalf("with no certificate: %v, want the CA error", err)
	}
	if err := client.CoreV1().Secrets("workspace-a").Delete(context.Background(), "proxy-tls", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := listPods(t, UserRESTConfig(base, alice)); err == nil || !strings.Contains(err.Error(), "read the CA Secret workspace-a/proxy-tls") {
		t.Fatalf("with the Secret gone: %v, want the CA error", err)
	}
	if got := proxySeen(); len(got) != 1 {
		t.Fatalf("proxy requests = %+v, want only the first call", got)
	}
	if _, err := client.CoreV1().Secrets("workspace-a").Create(context.Background(), caSecret("workspace-a", "proxy-tls", map[string][]byte{"ca.crt": proxyCA}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := listPods(t, UserRESTConfig(base, alice)); err != nil {
		t.Fatalf("after the Secret was fixed: %v", err)
	}
	if got := apiSeen(); len(got) != 0 {
		t.Fatalf("a token call fell back to the API server: %+v", got)
	}
}

func TestUserTokenCASecret_MissingSecretStopsStartup(t *testing.T) {
	s := mustParseUserTokenServer(t, "https://proxy.example.com", "", "")
	if err := s.UseCASecret("workspace-a", "proxy-tls", ""); err != nil {
		t.Fatal(err)
	}
	if err := s.ca.useClient(fake.NewSimpleClientset()); err == nil || !strings.Contains(err.Error(), "workspace-a/proxy-tls") {
		t.Fatalf("missing Secret at startup: %v, want an error naming it", err)
	}
}

func TestUserTokenCASecret_KeptUntilRefresh(t *testing.T) {
	client := fake.NewSimpleClientset(caSecret("workspace-a", "proxy-tls", map[string][]byte{"ca.crt": []byte("x")}))
	old := caSecretRefresh
	caSecretRefresh = time.Hour
	t.Cleanup(func() { caSecretRefresh = old })
	gets := 0
	client.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) { gets++; return false, nil, nil })
	c := &userTokenCA{secret: &caSecretRef{namespace: "workspace-a", name: "proxy-tls", key: "ca.crt"}}
	_ = c.useClient(client)
	_, _ = c.load()
	if gets != 1 {
		t.Fatalf("Secret read %d times within the refresh period, want 1", gets)
	}
}

// A rotated CA is used once the refresh period passes, not before, and a
// read that fails after a good one fails closed rather than keeping the old CA.
func TestUserTokenCASecret_FollowsRotationAfterRefresh(t *testing.T) {
	first, err := os.ReadFile(otherCAFile(t))
	if err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(otherCAFile(t))
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset(caSecret("workspace-a", "proxy-tls", map[string][]byte{"ca.crt": first}))
	c := &userTokenCA{secret: &caSecretRef{namespace: "workspace-a", name: "proxy-tls", key: "ca.crt"}}
	if err := c.useClient(client); err != nil {
		t.Fatal(err)
	}
	setCASecretData(t, client, map[string][]byte{"ca.crt": second})
	if got, err := c.load(); err != nil || string(got) != string(first) {
		t.Fatalf("within the refresh period: %v, want the first CA", err)
	}
	c.read = time.Now().Add(-2 * caSecretRefresh)
	if got, err := c.load(); err != nil || string(got) != string(second) {
		t.Fatalf("after the refresh period: %v, want the rotated CA", err)
	}
	client.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(corev1.Resource("secrets"), "proxy-tls", errors.New("denied"))
	})
	c.read = time.Now().Add(-2 * caSecretRefresh)
	if got, err := c.load(); err == nil || got != nil {
		t.Fatalf("after a denied read: %q, %v; want no CA and an error", got, err)
	}
}

// A read that fails on the way to the Secret keeps the CA that read last and
// tries again soon; it doesn't turn away people's calls.
func TestUserTokenCASecret_TransientErrorKeepsTheLastCA(t *testing.T) {
	good, err := os.ReadFile(otherCAFile(t))
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset(caSecret("workspace-a", "proxy-tls", map[string][]byte{"ca.crt": good}))
	c := &userTokenCA{secret: &caSecretRef{namespace: "workspace-a", name: "proxy-tls", key: "ca.crt"}}
	if err := c.useClient(client); err != nil {
		t.Fatal(err)
	}
	fail := true
	client.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		if fail {
			return true, nil, apierrors.NewServerTimeout(corev1.Resource("secrets"), "get", 1)
		}
		return false, nil, nil
	})
	c.read = time.Now().Add(-2 * caSecretRefresh)
	if got, err := c.load(); err != nil || string(got) != string(good) {
		t.Fatalf("after a timeout: %v, want the last good CA", err)
	}
	if c.wait != caSecretRetry {
		t.Fatalf("next read in %s, want %s", c.wait, caSecretRetry)
	}
	fail = false
	c.read = time.Now().Add(-caSecretRetry)
	if got, err := c.load(); err != nil || string(got) != string(good) || c.wait != caSecretRefresh {
		t.Fatalf("after recovering: %v, wait %s", err, c.wait)
	}
}

// While one call reads the Secret, the others get the last answer at once.
func TestUserTokenCASecret_SlowReadDoesNotStallOtherCalls(t *testing.T) {
	good, err := os.ReadFile(otherCAFile(t))
	if err != nil {
		t.Fatal(err)
	}
	client := fake.NewSimpleClientset(caSecret("workspace-a", "proxy-tls", map[string][]byte{"ca.crt": good}))
	c := &userTokenCA{secret: &caSecretRef{namespace: "workspace-a", name: "proxy-tls", key: "ca.crt"}}
	if err := c.useClient(client); err != nil {
		t.Fatal(err)
	}
	release, started := make(chan struct{}), make(chan struct{})
	client.PrependReactor("get", "secrets", func(clienttesting.Action) (bool, runtime.Object, error) {
		close(started)
		<-release
		return false, nil, nil
	})
	c.read = time.Now().Add(-2 * caSecretRefresh)
	done := make(chan struct{})
	go func() { _, _ = c.load(); close(done) }()
	<-started
	got, err := c.load()
	if err != nil || string(got) != string(good) {
		t.Fatalf("during a slow read: %v, want the last CA at once", err)
	}
	close(release)
	<-done
}
