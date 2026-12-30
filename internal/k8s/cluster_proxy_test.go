package k8s

import (
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/settings"
)

func TestParseClusterProxyURL(t *testing.T) {
	for _, raw := range []string{"http://proxy:3128", "http://proxy:3128/", "https://user:pass@proxy.example.com:8443", "socks5://127.0.0.1:1080", " socks5://bastion:1080 "} {
		if _, err := ParseClusterProxyURL(raw); err != nil {
			t.Errorf("ParseClusterProxyURL(%q) = %v, want accepted", raw, err)
		}
	}
	for _, raw := range []string{"", "ftp://proxy:21", "socks4://proxy:1080", "http://", "http://:3128"} {
		if _, err := ParseClusterProxyURL(raw); err == nil {
			t.Errorf("ParseClusterProxyURL(%q) accepted, want rejected", raw)
		}
	}
	// Leaving the scheme out is the likely mistake, whatever the host looks like.
	for _, raw := range []string{"proxy:3128", "127.0.0.1:1080", "localhost:3128", "proxy.corp"} {
		if _, err := ParseClusterProxyURL(raw); err == nil || !strings.Contains(err.Error(), "must start with http://, https:// or socks5://") {
			t.Errorf("ParseClusterProxyURL(%q) = %v, want the scheme named", raw, err)
		}
	}
	// The context list shows the address without its sign-in and query, so a
	// path would be the one part of it shown as typed.
	for _, raw := range []string{"http://proxy:3128/secret", "http://proxy:3128?token=x", "http://proxy:3128/#x"} {
		if _, err := ParseClusterProxyURL(raw); err == nil || !strings.Contains(err.Error(), "after the host and port") {
			t.Errorf("ParseClusterProxyURL(%q) = %v, want refused for what follows the host", raw, err)
		}
	}
}

func stubSavedClusterProxies(t *testing.T, saved map[string]settings.ClusterProxy, err error) {
	t.Helper()
	orig := savedClusterProxy
	savedClusterProxy = func(binding string) (settings.ClusterProxy, error) { return saved[binding], err }
	t.Cleanup(func() { savedClusterProxy = orig })
}

func TestApplyClusterProxy(t *testing.T) {
	const server = "https://10.0.0.1:6443"
	stubSavedClusterProxies(t, map[string]settings.ClusterProxy{
		"via-socks":    {URL: "socks5://127.0.0.1:1080", Server: server},
		"broken":       {URL: "ftp://x", Server: server},
		"other-server": {URL: "socks5://127.0.0.1:1080", Server: "https://10.9.9.9:6443"},
		"no-server":    {URL: "socks5://127.0.0.1:1080"},
		"unverified":   {URL: "socks5://127.0.0.1:1080", Server: server, InsecureTLS: true},
	}, nil)

	req, _ := http.NewRequest(http.MethodGet, server+"/version", nil)

	// The kubeconfig may write the same server with other casing or a trailing slash.
	config := &rest.Config{Host: "HTTPS://10.0.0.1:6443/"}
	if applied := applyClusterProxy(config, "via-socks", "via-socks"); applied != "socks5://127.0.0.1:1080" {
		t.Fatalf("applied = %q", applied)
	}
	if u, _ := config.Proxy(req); u == nil || u.String() != "socks5://127.0.0.1:1080" {
		t.Fatalf("proxy = %v, want socks5://127.0.0.1:1080", u)
	}

	kubeconfigProxy := func(*http.Request) (*url.URL, error) { return nil, nil }
	// A saved proxy Radar can't use never stops the connection, and never
	// replaces what the kubeconfig says: the entry is invalid, it was saved
	// for the server this name pointed at before, or nobody approved a server.
	for _, binding := range []string{"no-proxy-saved", "broken", "other-server", "no-server"} {
		untouched := &rest.Config{Host: server, Proxy: kubeconfigProxy}
		if applied := applyClusterProxy(untouched, binding, binding); applied != "" || untouched.Proxy == nil {
			t.Fatalf("%s: applied = %q, kubeconfig proxy kept = %v", binding, applied, untouched.Proxy != nil)
		}
	}

	// The question about an unverified cluster is asked when saving. A
	// cluster that stops verifying afterwards was never asked about.
	stoppedVerifying := &rest.Config{Host: server, Proxy: kubeconfigProxy}
	stoppedVerifying.Insecure = true
	if applied := applyClusterProxy(stoppedVerifying, "via-socks", "via-socks"); applied != "" {
		t.Fatalf("a cluster that stopped verifying its certificate got the proxy %q without being asked", applied)
	}
	accepted := &rest.Config{Host: server}
	accepted.Insecure = true
	if applied := applyClusterProxy(accepted, "unverified", "unverified"); applied == "" {
		t.Fatal("a proxy saved for an unverified cluster, which the user accepted, was not used")
	}
	if applied := applyClusterProxy(&rest.Config{Host: server}, "unverified", "unverified"); applied == "" {
		t.Fatal("a cluster that started verifying its certificate lost its proxy")
	}
}

// One damaged file must not lock out the contexts that need no proxy.
func TestApplyClusterProxyConnectsWithoutOneWhenSavedProxiesCantBeRead(t *testing.T) {
	stubSavedClusterProxies(t, nil, errors.New("not valid JSON"))

	kubeconfigProxy := func(*http.Request) (*url.URL, error) { return nil, nil }
	config := &rest.Config{Proxy: kubeconfigProxy}
	if applied := applyClusterProxy(config, "prod", "prod"); applied != "" || config.Proxy == nil {
		t.Fatalf("applied = %q, kubeconfig proxy kept = %v", applied, config.Proxy != nil)
	}
}

// The context list is where the user learns that a saved proxy isn't in use,
// or that the connection hasn't picked up what was saved.
func TestAnnotateContextProxies(t *testing.T) {
	t.Cleanup(SetTestLocalMode())
	for _, name := range []string{"current", "invalid", "moved", "plain", "stopped-verifying"} {
		t.Cleanup(SetTestRegistryEntry(name, "/kube/config", name))
	}
	saved := map[string]settings.ClusterProxy{
		ContextBindingFor("current"):           {URL: "socks5://user:secret@bastion:1080", Server: "https://current:6443"},
		ContextBindingFor("invalid"):           {URL: "http://proxy:3128/secret-path", Server: "https://invalid:6443"},
		ContextBindingFor("moved"):             {URL: "http://proxy:3128", Server: "https://old:6443"},
		ContextBindingFor("stopped-verifying"): {URL: "http://proxy:3128", Server: "https://lab:6443"},
	}
	stubSavedClusterProxies(t, saved, nil)
	setActive := func(proxy string) {
		clientMu.Lock()
		activeClusterProxy = proxy
		clientMu.Unlock()
	}
	t.Cleanup(func() { setActive("") })
	list := func() map[string]ContextInfo {
		contexts := []ContextInfo{
			{Name: "current", Server: "https://current:6443", IsCurrent: true},
			{Name: "invalid", Server: "https://invalid:6443"},
			{Name: "moved", Server: "https://new:6443"},
			{Name: "plain", Server: "https://plain:6443"},
			{Name: "stopped-verifying", Server: "https://lab:6443", InsecureTLS: true},
		}
		if err := AnnotateContextProxies(contexts); err != nil {
			t.Fatal(err)
		}
		byName := map[string]ContextInfo{}
		for _, c := range contexts {
			byName[c.Name] = c
		}
		return byName
	}

	setActive("socks5://user:secret@bastion:1080")
	got := list()
	if c := got["current"]; c.ProxyURL != "socks5://bastion:1080" || c.ProxyIssue != "" || c.ProxyPending {
		t.Fatalf("current = %+v", c)
	}
	// What a hand-edited entry carries after the host is never shown.
	if c := got["invalid"]; c.ProxyURL != "http://proxy:3128" || c.ProxyIssue != ProxyIssueInvalid || c.ProxyPending {
		t.Fatalf("invalid = %+v", c)
	}
	if c := got["moved"]; c.ProxyURL != "http://proxy:3128" || c.ProxyIssue != ProxyIssueServerChanged {
		t.Fatalf("moved = %+v", c)
	}
	if c := got["stopped-verifying"]; c.ProxyURL != "http://proxy:3128" || c.ProxyIssue != ProxyIssueInsecureTLS {
		t.Fatalf("stopped-verifying = %+v", c)
	}
	if c := got["plain"]; c.ProxyURL != "" || c.ProxyIssue != "" || c.ProxyPending {
		t.Fatalf("plain = %+v", c)
	}

	// Saved after the connection was made, or removed since: either way the
	// connection is on another route than the one saved now.
	setActive("")
	if !list()["current"].ProxyPending {
		t.Fatal("a proxy saved without a reconnect must read as pending")
	}
	setActive("socks5://user:secret@bastion:1080")
	delete(saved, ContextBindingFor("current"))
	if !list()["current"].ProxyPending {
		t.Fatal("a proxy removed without a reconnect must read as pending")
	}

	// A proxy Radar doesn't use is not a pending change: reconnecting would
	// not pick it up, so the issue is what the user is told.
	setActive("")
	saved[ContextBindingFor("current")] = settings.ClusterProxy{URL: "http://proxy:3128", Server: "https://elsewhere:6443"}
	if c := list()["current"]; c.ProxyPending || c.ProxyIssue != ProxyIssueServerChanged {
		t.Fatalf("current with an unusable proxy = %+v", c)
	}
}

func TestAnnotateContextProxiesReportsAnUnreadableFileOnEveryContext(t *testing.T) {
	t.Cleanup(SetTestLocalMode())
	t.Cleanup(SetTestRegistryEntry("prod", "/kube/config", "prod"))
	stubSavedClusterProxies(t, nil, errors.New("can't read it"))
	contexts := []ContextInfo{{Name: "prod", IsCurrent: true}, {Name: "other"}}
	if err := AnnotateContextProxies(contexts); err == nil {
		t.Fatal("want the read error")
	}
	for _, c := range contexts {
		if c.ProxyError != "can't read it" || c.ProxyPending || c.ProxyIssue != "" {
			t.Fatalf("%+v", c)
		}
	}
}

// A context's display name gains a source suffix when another kubeconfig adds
// one of the same name; the binding follows the file and in-file name instead,
// so a saved proxy neither moves to the other cluster nor gets lost.
func TestContextBindingForSeparatesSameNamedContexts(t *testing.T) {
	t.Cleanup(SetTestRegistryEntry("prod", "/kube/a.yaml", "prod"))
	t.Cleanup(SetTestRegistryEntry("prod (b)", "/kube/b.yaml", "prod"))

	a, b := ContextBindingFor("prod"), ContextBindingFor("prod (b)")
	if a == "" || b == "" || a == b {
		t.Fatalf("bindings = %q, %q; want two distinct non-empty bindings", a, b)
	}
	if a != sourceContextBinding("/kube/a.yaml", "prod") {
		t.Fatal("binding must follow the source file and in-file name")
	}
	if ContextBindingFor("unknown") != "" {
		t.Fatal("an unknown context has no binding")
	}
}

// The key a proxy is saved under (ContextBindingFor, used by the API) must be
// the one prepareContext reads when it connects, in single-file and
// multi-file mode alike.
func TestSavedProxyReachesPreparedContext(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Cleanup(SetTestLocalMode())
	kubeconfig := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(kubeconfig, []byte(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "https://10.0.0.1:6443"}}]
users: [{name: u, user: {token: t}}]
contexts: [{name: prod, context: {cluster: c, user: u}}]
current-context: prod
`), 0o600); err != nil {
		t.Fatal(err)
	}
	clientMu.Lock()
	prevPath, prevRegistry := kubeconfigPath, contextRegistry
	clientMu.Unlock()
	t.Cleanup(func() {
		clientMu.Lock()
		kubeconfigPath, contextRegistry = prevPath, prevRegistry
		clientMu.Unlock()
	})

	for _, tc := range []struct {
		mode, name string
		registry   map[string]contextEntry
	}{
		{"single file", "prod", nil},
		{"multi file", "prod (b)", map[string]contextEntry{"prod (b)": {SourceFile: kubeconfig, InFileName: "prod"}}},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			clientMu.Lock()
			kubeconfigPath, contextRegistry = kubeconfig, tc.registry
			clientMu.Unlock()
			if err := settings.SetClusterProxy(ContextBindingFor(tc.name), settings.ClusterProxy{URL: "socks5://127.0.0.1:1080", Server: "https://10.0.0.1:6443"}); err != nil {
				t.Fatal(err)
			}
			p, err := prepareContext(tc.name)
			if err != nil {
				t.Fatal(err)
			}
			req, _ := http.NewRequest(http.MethodGet, "https://10.0.0.1:6443/version", nil)
			if u, _ := p.config.Proxy(req); p.proxy == "" || u == nil || u.String() != "socks5://127.0.0.1:1080" {
				t.Fatalf("prepared proxy = %q / %v, want the saved socks5 proxy", p.proxy, u)
			}
		})
	}
}

func TestResetTestStateClearsTheActiveClusterProxy(t *testing.T) {
	clientMu.Lock()
	activeClusterProxy = "socks5://127.0.0.1:1080"
	clientMu.Unlock()
	ResetTestState()
	clientMu.RLock()
	defer clientMu.RUnlock()
	if activeClusterProxy != "" {
		t.Fatalf("activeClusterProxy = %q after ResetTestState", activeClusterProxy)
	}
}
