package helm

import (
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"

	"k8s.io/client-go/rest"
)

func TestRESTConfigGetter_ToRESTConfig_NoImpersonation(t *testing.T) {
	src := &rest.Config{Host: "https://kubernetes.default.svc"}
	g := newRESTConfigGetter(src, "kube-system", nil)

	cfg, err := g.ToRESTConfig()
	if err != nil {
		t.Fatalf("ToRESTConfig: %v", err)
	}
	if cfg.Host != src.Host {
		t.Errorf("Host = %q, want %q", cfg.Host, src.Host)
	}
	if cfg.Impersonate.UserName != "" {
		t.Errorf("Impersonate.UserName = %q, want empty", cfg.Impersonate.UserName)
	}
	// Must be a copy — mutating result must not bleed into the source.
	cfg.Host = "mutated"
	if src.Host == "mutated" {
		t.Error("ToRESTConfig returned shared pointer; expected a copy")
	}
}

func TestRESTConfigGetter_ToRESTConfig_WithImpersonation(t *testing.T) {
	src := &rest.Config{Host: "https://kubernetes.default.svc"}
	srcGroups := []string{"viewers"}
	g := newRESTConfigGetter(src, "default", &pkgauth.User{Username: "alice@example.com", Groups: srcGroups})

	cfg, err := g.ToRESTConfig()
	if err != nil {
		t.Fatalf("ToRESTConfig: %v", err)
	}
	if cfg.Impersonate.UserName != "alice@example.com" {
		t.Errorf("Impersonate.UserName = %q, want alice@example.com", cfg.Impersonate.UserName)
	}
	if len(cfg.Impersonate.Groups) != 1 || cfg.Impersonate.Groups[0] != "viewers" {
		t.Errorf("Impersonate.Groups = %v, want [viewers]", cfg.Impersonate.Groups)
	}
	if src.Impersonate.UserName != "" {
		t.Error("source rest.Config was mutated; impersonation must apply only to the copy")
	}
	// Groups must not share storage with the caller's slice — mutating
	// the returned config's groups must not bleed into the source.
	cfg.Impersonate.Groups[0] = "mutated"
	if srcGroups[0] != "viewers" {
		t.Errorf("ToRESTConfig leaked Groups slice; src[0] = %q, want viewers", srcGroups[0])
	}
}

func TestRESTConfigGetter_ToRESTConfig_NilConfig(t *testing.T) {
	g := newRESTConfigGetter(nil, "default", nil)
	if _, err := g.ToRESTConfig(); err == nil {
		t.Fatal("ToRESTConfig with nil config: want error, got nil")
	}
}

func TestRESTConfigGetter_ToRawKubeConfigLoader_NamespaceOverride(t *testing.T) {
	g := newRESTConfigGetter(&rest.Config{Host: "https://example"}, "my-ns", nil)
	loader := g.ToRawKubeConfigLoader()
	ns, _, err := loader.Namespace()
	if err != nil {
		t.Fatalf("Namespace(): %v", err)
	}
	if ns != "my-ns" {
		t.Errorf("Namespace = %q, want my-ns", ns)
	}
}

// TestRESTConfigGetter_DiscoveryAndMapper_NoDeadlock exercises the
// ToDiscoveryClient → ToRESTMapper chain Helm uses on every install /
// upgrade / resource-builder call. ToRESTMapper used to acquire the
// getter's mutex and then call ToDiscoveryClient, which re-acquires the
// same non-reentrant sync.Mutex — deadlocking the first call.
//
// The cfg.Host is bogus on purpose: discovery client construction is
// lazy (no network until a request is made), so we get to test the
// locking discipline without standing up a fake apiserver.
func TestRESTConfigGetter_DiscoveryAndMapper_NoDeadlock(t *testing.T) {
	g := newRESTConfigGetter(&rest.Config{Host: "https://nowhere.invalid"}, "default", nil)

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := g.ToDiscoveryClient(); err != nil {
			t.Errorf("ToDiscoveryClient: %v", err)
		}
		if _, err := g.ToRESTMapper(); err != nil {
			t.Errorf("ToRESTMapper: %v", err)
		}
		// Second call must also return without blocking — both should
		// hit their cached paths.
		if _, err := g.ToRESTMapper(); err != nil {
			t.Errorf("ToRESTMapper (cached): %v", err)
		}
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("ToDiscoveryClient/ToRESTMapper deadlocked")
	}
}

func TestActionConfigUsesCapturedRESTConfig(t *testing.T) {
	for _, host := range []string{"https://example", "https://kubernetes.default.svc"} {
		previous := k8s.SetTestConfig(&rest.Config{Host: host})
		client := &Client{conn: k8s.Current()}
		k8s.SetTestConfig(previous)
		cfg, err := client.getActionConfig("kube-system")
		if err != nil {
			t.Fatal(err)
		}
		resolved, err := cfg.RESTClientGetter.ToRESTConfig()
		if err != nil || resolved.Host != host {
			t.Fatalf("config = %v, %v; want %s", resolved, err, host)
		}
		ns, _, err := cfg.RESTClientGetter.(*restConfigGetter).ToRawKubeConfigLoader().Namespace()
		if err != nil || ns != "kube-system" {
			t.Fatalf("namespace = %s, %v", ns, err)
		}
	}
	if _, err := (&Client{}).getActionConfig("default"); err == nil {
		t.Fatal("expected missing config error")
	}
}

func TestRESTConfigGetter_ToRESTConfig_UserTokenMode(t *testing.T) {
	pkgauth.SetCredentialMode(pkgauth.CredentialsUserToken)
	t.Cleanup(func() { pkgauth.SetCredentialMode(pkgauth.CredentialsImpersonate) })
	src := &rest.Config{Host: "https://kubernetes.default.svc", BearerToken: "sa-token", BearerTokenFile: "/var/run/secrets/token"}
	g := newRESTConfigGetter(src, "default", &pkgauth.User{Username: "oidc:alice", Token: "alice-token"})

	cfg, err := g.ToRESTConfig()
	if err != nil {
		t.Fatalf("ToRESTConfig: %v", err)
	}
	if cfg.BearerToken != "alice-token" || cfg.BearerTokenFile != "" || cfg.Impersonate.UserName != "" {
		t.Fatalf("Helm config = token %q file %q impersonate %q, want only the user's token", cfg.BearerToken, cfg.BearerTokenFile, cfg.Impersonate.UserName)
	}
}

func TestActionConfigUsesCallerToken(t *testing.T) {
	pkgauth.SetCredentialMode(pkgauth.CredentialsUserToken)
	t.Cleanup(func() { pkgauth.SetCredentialMode(pkgauth.CredentialsImpersonate) })
	action, err := NewStandaloneClient(&rest.Config{Host: "https://example"}).getActionConfigForUser("default", &pkgauth.User{Username: "oidc:alice", Token: "alice-token"})
	if err != nil {
		t.Fatal(err)
	}
	got := action.RESTClientGetter
	cfg, err := got.ToRESTConfig()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BearerToken != "alice-token" {
		t.Fatalf("getter = %T with token %q, want the user's token on the resolved config", got, cfg.BearerToken)
	}
}

// The proxy Radar connects through (a saved per-context proxy) must reach
// Helm's config, for Radar's identity and for an impersonated user.
func TestActionConfigKeepsConnectionProxy(t *testing.T) {
	proxy, _ := url.Parse("socks5://127.0.0.1:1080")
	client := NewStandaloneClient(&rest.Config{Host: "https://10.0.0.1:6443", Proxy: http.ProxyURL(proxy)})
	for _, user := range []*pkgauth.User{nil, {Username: "alice"}} {
		action, err := client.getActionConfigForUser("default", user)
		if err != nil {
			t.Fatal(err)
		}
		cfg, err := action.RESTClientGetter.ToRESTConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Proxy == nil {
			t.Fatalf("user %v: Helm's config has no proxy; it would connect directly", user)
		}
		req, _ := http.NewRequest(http.MethodGet, "https://10.0.0.1:6443/version", nil)
		if u, _ := cfg.Proxy(req); u == nil || u.String() != proxy.String() {
			t.Fatalf("user %v: Helm proxy = %v, want %v", user, u, proxy)
		}
	}
}
