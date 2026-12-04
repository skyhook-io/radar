package cloud

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"testing"
)

func resetHubAPI(t *testing.T) {
	t.Helper()
	old := currentHubAPI.Load()
	currentHubAPI.Store(nil)
	t.Cleanup(func() { currentHubAPI.Store(old) })
}

func TestHubAPIIsUnsetBeforeTheTunnelConnects(t *testing.T) {
	resetHubAPI(t)
	if _, ok := CurrentHubAPI(); ok {
		t.Fatal("credentials before any connection")
	}
}

func TestHubAPIOriginComesFromTheTunnelURLOrAPIOrigin(t *testing.T) {
	resetHubAPI(t)
	publishHubAPI(Config{URL: "wss://api.radarhq.io/agent", Token: "rhc_a"})
	got, ok := CurrentHubAPI()
	if !ok || got.Origin != "https://api.radarhq.io" || got.Token != "rhc_a" || got.Client == nil {
		t.Fatalf("token mode: %+v %v", got, ok)
	}
	// Enrollment: the agent URL can sit on another host than the API.
	publishHubAPI(Config{URL: "wss://agents.example.com/agent", APIOrigin: "https://hub.example.com", Token: "rhc_b"})
	if got, _ := CurrentHubAPI(); got.Origin != "https://hub.example.com" || got.Token != "rhc_b" {
		t.Fatalf("enrollment: %+v", got)
	}
}

func TestHubAPIClientKeepsTheTunnelsTLSPolicy(t *testing.T) {
	resetHubAPI(t)
	pool := x509.NewCertPool()
	publishHubAPI(Config{URL: "wss://hub.internal/agent", Token: "rhc_a", CA: pool})
	got, _ := CurrentHubAPI()
	tr, ok := got.Client.Transport.(*http.Transport)
	if !ok || tr.TLSClientConfig == nil || tr.TLSClientConfig.RootCAs != pool {
		t.Fatalf("transport %+v", got.Client.Transport)
	}
	if tr.Proxy == nil {
		t.Fatal("the client ignores HTTPS_PROXY")
	}
}

func TestHubAPIClientDoesNotFollowRedirects(t *testing.T) {
	resetHubAPI(t)
	var followed bool
	target := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { followed = true }))
	defer target.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusFound)
	}))
	defer srv.Close()
	publishHubAPI(Config{URL: "ws" + srv.URL[len("http"):] + "/agent", Token: "rhc_a"})
	got, _ := CurrentHubAPI()
	resp, err := got.Client.Get(got.Origin + "/api/agent/vulnerability-intel")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if followed || resp.StatusCode != http.StatusFound {
		t.Fatalf("followed %v status %d", followed, resp.StatusCode)
	}
}
