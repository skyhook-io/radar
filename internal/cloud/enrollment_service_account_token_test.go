package cloud

import (
	"context"
	"crypto/x509"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
)

const testServiceAccountToken = "eyJhbGciOiJSUzI1NiIsImtpZCI6ImsifQ.eyJzdWIiOiJzeXN0ZW06c2VydmljZWFjY291bnQ6cmFkYXI6cmFkYXIifQ.c2lnbmF0dXJl"

func writeServiceAccountTokenFile(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func serviceAccountTokenClient(t *testing.T, hubURL, tokenFile string) *EnrollClient {
	t.Helper()
	client, err := NewServiceAccountTokenEnrollClient(hubURL, tokenFile, nil)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestServiceAccountTokenEnrollmentSendsTheTokenInOneRequest(t *testing.T) {
	type seen struct {
		method, path string
		auth         []string
		body         EnrollRequest
	}
	var requests []seen
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s := seen{method: r.Method, path: r.URL.Path, auth: r.Header.Values("Authorization")}
		_ = json.NewDecoder(r.Body).Decode(&s.body)
		requests = append(requests, s)
		_ = json.NewEncoder(w).Encode(map[string]string{"cluster_id": "cluster", "token": "rhc_live", "agent_url": "wss://hub.example.com/agent", "org_id": "org_hub", "org_name": "Hub org"})
	}))
	defer srv.Close()

	file := writeServiceAccountTokenFile(t, "\n  "+testServiceAccountToken+" \r\n")
	req := EnrollRequest{AgentUID: testClusterUID, Namespace: "radar", Release: "radar", Name: "prod", NameSource: "api_server"}
	res, err := serviceAccountTokenClient(t, srv.URL, file).Enroll(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.ClusterID != "cluster" || res.Token != "rhc_live" || res.AgentURL != "wss://hub.example.com/agent" || res.OrganizationID != "org_hub" || res.OrganizationName != "Hub org" {
		t.Fatalf("result = %+v", res)
	}
	if len(requests) != 1 {
		t.Fatalf("made %d requests, want one enroll call: %+v", len(requests), requests)
	}
	got := requests[0]
	if got.method != http.MethodPost || got.path != enrollPath {
		t.Fatalf("request = %s %s", got.method, got.path)
	}
	if len(got.auth) != 1 || got.auth[0] != "RadarClusterToken "+testServiceAccountToken {
		t.Fatalf("Authorization = %q", got.auth)
	}
	if got.body != req {
		t.Fatalf("body = %+v, want %+v", got.body, req)
	}
}

func TestServiceAccountTokenIsReadAgainBeforeEachAttempt(t *testing.T) {
	var tokens []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tokens = append(tokens, r.Header.Get("Authorization"))
		_ = json.NewEncoder(w).Encode(map[string]string{"cluster_id": "cluster", "token": "rhc_live", "agent_url": "wss://hub.example.com/agent"})
	}))
	defer srv.Close()
	file := writeServiceAccountTokenFile(t, "first.token.one\n")
	client := serviceAccountTokenClient(t, srv.URL, file)
	if _, err := client.Enroll(context.Background(), EnrollRequest{Name: "prod"}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("second.token.two\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := client.Enroll(context.Background(), EnrollRequest{Name: "prod"}); err != nil {
		t.Fatal(err)
	}
	if len(tokens) != 2 || tokens[0] != "RadarClusterToken first.token.one" || tokens[1] != "RadarClusterToken second.token.two" {
		t.Fatalf("tokens sent = %q", tokens)
	}
}

func TestServiceAccountTokenFileProblemsFailBeforeAnyRequest(t *testing.T) {
	missing := filepath.Join(t.TempDir(), "token")
	for name, file := range map[string]string{
		"missing":          missing,
		"empty":            writeServiceAccountTokenFile(t, ""),
		"whitespace only":  writeServiceAccountTokenFile(t, " \n\t\n"),
		"not a token":      writeServiceAccountTokenFile(t, "rhe_AbCdEfGhIjKlMnOpQrStUvWxYz\n"),
		"two tokens":       writeServiceAccountTokenFile(t, "a.b.c\nd.e.f\n"),
		"header injection": writeServiceAccountTokenFile(t, "a.b.c\r\nX-Other: 1"),
		"too large":        writeServiceAccountTokenFile(t, strings.Repeat("a", maxServiceAccountTokenBytes)+".b.c"),
	} {
		t.Run(name, func(t *testing.T) {
			calls := 0
			srv := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { calls++ }))
			defer srv.Close()
			_, err := serviceAccountTokenClient(t, srv.URL, file).Enroll(context.Background(), EnrollRequest{Name: "prod"})
			if err == nil {
				t.Fatal("enrolled with an unusable token file")
			}
			if !strings.Contains(err.Error(), file) {
				t.Fatalf("error does not name the token file: %v", err)
			}
			var refusal *EnrollError
			if errors.As(err, &refusal) {
				t.Fatalf("a local file problem was reported as a Hub refusal: %v", err)
			}
			if calls != 0 {
				t.Fatalf("made %d requests with an unusable token file", calls)
			}
		})
	}
}

func TestServiceAccountTokenIsNotSentAcrossARedirect(t *testing.T) {
	forwarded := 0
	destination := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { forwarded++ }))
	defer destination.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL+enrollPath, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	client := serviceAccountTokenClient(t, srv.URL, writeServiceAccountTokenFile(t, testServiceAccountToken))
	if _, err := client.Enroll(context.Background(), EnrollRequest{Name: "prod"}); err == nil {
		t.Fatal("a redirected enroll call succeeded")
	}
	if forwarded != 0 {
		t.Fatal("the token followed a redirect")
	}
}

func TestServiceAccountTokenEnrollmentRequiresTrustedTLS(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]string{"cluster_id": "cluster", "token": "rhc_live", "agent_url": "wss://hub.example.com/agent"})
	}))
	defer srv.Close()
	file := writeServiceAccountTokenFile(t, testServiceAccountToken)
	if _, err := serviceAccountTokenClient(t, srv.URL, file).Enroll(context.Background(), EnrollRequest{Name: "prod"}); err == nil {
		t.Fatal("self-signed TLS accepted without a trusted CA")
	}
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	client, err := NewServiceAccountTokenEnrollClient(srv.URL, file, roots)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := client.Enroll(context.Background(), EnrollRequest{Name: "prod"}); err != nil {
		t.Fatalf("private CA did not enable verified TLS: %v", err)
	}

	cfg := EnrollmentConfig{
		HubOrigin: srv.URL, ServiceAccountTokenFile: file, Client: func() kubernetes.Interface { return newEnrollClientset() },
		Namespace: testNamespace, Release: "radar",
		Tunnel: Config{Handler: http.NotFoundHandler(), InsecureSkipVerify: true},
	}
	if _, err := newEnroller(cfg); err == nil {
		t.Fatal("ServiceAccount token enrollment accepted unverified TLS")
	}
}

func TestServiceAccountTokenEnrollmentRefusesASecondCredential(t *testing.T) {
	base := EnrollmentConfig{
		HubOrigin: "https://hub.example.com", ServiceAccountTokenFile: writeServiceAccountTokenFile(t, testServiceAccountToken),
		Client: func() kubernetes.Interface { return newEnrollClientset() }, Namespace: testNamespace, Release: "radar",
		Tunnel: Config{Handler: http.NotFoundHandler()},
	}
	if _, err := newEnroller(base); err != nil {
		t.Fatalf("token alone: %v", err)
	}
	for name, mutate := range map[string]func(*EnrollmentConfig){
		"enrollment key": func(c *EnrollmentConfig) { c.KeyFile = writeKeyFile(t, testKey) },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := base
			mutate(&cfg)
			if _, err := newEnroller(cfg); err == nil {
				t.Fatal("two enrollment credentials were accepted")
			}
		})
	}
}

func TestServiceAccountTokenRefusalsWaitAndExplain(t *testing.T) {
	file := writeServiceAccountTokenFile(t, testServiceAccountToken)
	regular := func(d time.Duration) bool { return d == 0 }
	long := func(d time.Duration) bool { return d >= 10*time.Minute && d < 12*time.Minute+time.Millisecond }
	tests := []struct {
		name  string
		reply hubReply
		code  string
		// wants are parts the log line must carry; %hub and %file stand for
		// the Hub address and the token file.
		wants []string
		delay func(time.Duration) bool
		long  bool
	}{
		{"token not accepted", refusal(401, "cluster_token_rejected", "The token's audience is not this Hub."), "cluster_token_rejected",
			[]string{"%hub", "%file", "The token's audience is not this Hub."}, regular, false},
		{"token not accepted, no Hub message", hubReply{status: 401, body: "{}"}, "",
			[]string{"%hub", "%file"}, regular, false},
		{"identity mismatch", refusal(403, "identity_mismatch", "This cluster's entry was joined with an enrollment key. An owner must remove it first."), "identity_mismatch",
			[]string{"This cluster's entry was joined with an enrollment key. An owner must remove it first."}, long, true},
		{"identity mismatch, no Hub message", refusal(403, "identity_mismatch", ""), "identity_mismatch",
			[]string{"owner"}, long, true},
		{"Hub without Cluster API join", hubReply{status: 404, body: "404 page not found\n"}, "",
			[]string{"%hub", "Cluster API join"}, regular, false},
		{"Hub join misconfigured", refusal(409, "cluster_api_join_unavailable", "This Hub has several organizations. A Hub admin must name the one Cluster API clusters join."), "cluster_api_join_unavailable",
			[]string{"A Hub admin must name the one Cluster API clusters join."}, long, true},
		{"Hub join misconfigured, no Hub message", refusal(409, "cluster_api_join_unavailable", ""), "cluster_api_join_unavailable",
			[]string{"Hub admin"}, long, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			hub := newFakeHub(t, tt.reply)
			client := serviceAccountTokenClient(t, hub.srv.URL, file)
			_, err := client.Enroll(context.Background(), EnrollRequest{Name: "prod"})
			var refused *EnrollError
			if !errors.As(err, &refused) || refused.StatusCode != tt.reply.status || refused.Code != tt.code {
				t.Fatalf("err = %v", err)
			}
			out := classifyEnrollError(err)
			for _, want := range tt.wants {
				want = strings.NewReplacer("%hub", client.HubOrigin, "%file", file).Replace(want)
				if !strings.Contains(out.reason, want) {
					t.Errorf("reason %q does not carry %q", out.reason, want)
				}
			}
			if !tt.delay(out.delay) || out.long != tt.long {
				t.Fatalf("delay = %s, long = %v", out.delay, out.long)
			}
			if n := len(hub.requests()); n != 1 {
				t.Fatalf("made %d requests for one attempt", n)
			}
		})
	}
}

func TestServiceAccountTokenEnrollmentKeepsRetryingWithTheTokenOnly(t *testing.T) {
	resetJoinState(t)
	fastEnrollDelays(t)
	logs := captureLog(t)
	hub := newFakeHub(t, refusal(401, "cluster_token_rejected", "No cluster in the Hub's list signed this token."))
	file := writeServiceAccountTokenFile(t, testServiceAccountToken)
	tunnel := newFakeTunnel()
	e, err := newEnroller(EnrollmentConfig{
		HubOrigin: hub.srv.URL, ServiceAccountTokenFile: file, Client: func() kubernetes.Interface { return newEnrollClientset() },
		Namespace: testNamespace, Release: "radar",
		Tunnel: Config{Handler: http.NotFoundHandler()},
	})
	if err != nil {
		t.Fatal(err)
	}
	e.runTunnel = tunnel.run
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = e.run(ctx); close(done) }()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	eventually(t, "several refused attempts", func() bool { return len(hub.requests()) >= 3 })
	eventually(t, "a log line naming the token file and the Hub", func() bool {
		l := logs()
		return strings.Contains(l, file) && strings.Contains(l, hub.srv.URL) && strings.Contains(l, "No cluster in the Hub's list signed this token.")
	})
	if len(tunnel.started()) != 0 {
		t.Fatal("a tunnel started after a refused join")
	}
	want := JoinStatus{Phase: JoinServiceAccountTokenRejected, HubMessage: "No cluster in the Hub's list signed this token."}
	if got := CurrentJoinStatus(); got != want {
		t.Fatalf("join status = %+v, want %+v", got, want)
	}

	// The Hub learns the cluster's key: the next retry joins.
	hub.setReplies(joined("rhc_capi"))
	eventually(t, "a join once the Hub accepts the token", func() bool { return len(tunnel.started()) == 1 })
	if got := tunnel.started()[0]; got.Token != "rhc_capi" || !got.Enrolled {
		t.Fatalf("tunnel config = %+v", got)
	}

	hub.mu.Lock()
	defer hub.mu.Unlock()
	for i, auth := range hub.keys {
		if auth != "RadarClusterToken "+testServiceAccountToken {
			t.Fatalf("attempt %d sent Authorization %q", i, auth)
		}
	}
	for _, req := range hub.reqs {
		if req.Namespace != testNamespace {
			t.Fatalf("namespace sent = %q, want the namespace Radar runs in", req.Namespace)
		}
	}
}

// A Hub served under a path gets the enroll call under that path.
func TestServiceAccountTokenEnrollmentUnderAHubPath(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		_ = json.NewEncoder(w).Encode(map[string]string{"cluster_id": "cluster", "token": "rhc_live", "agent_url": "wss://hub.example.com/radar-hub/agent"})
	}))
	defer srv.Close()
	client := serviceAccountTokenClient(t, srv.URL+"/radar-hub/", writeServiceAccountTokenFile(t, testServiceAccountToken))
	if client.HubOrigin != srv.URL+"/radar-hub" {
		t.Fatalf("HubOrigin = %q, want the path kept", client.HubOrigin)
	}
	if _, err := client.Enroll(context.Background(), EnrollRequest{Name: "prod"}); err != nil {
		t.Fatal(err)
	}
	if len(paths) != 1 || paths[0] != "/radar-hub"+enrollPath {
		t.Fatalf("requests = %v, want one to /radar-hub%s", paths, enrollPath)
	}
}

// A token file Radar can't read never reaches the Hub, so the join status
// must point at the pod's token volume, not at an answer from the Hub.
func TestServiceAccountTokenFileProblemIsNotBlamedOnTheHub(t *testing.T) {
	calls := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { calls++ }))
	t.Cleanup(srv.Close)
	for name, file := range map[string]string{
		"missing": filepath.Join(t.TempDir(), "token"),
		"empty":   writeServiceAccountTokenFile(t, ""),
	} {
		t.Run(name, func(t *testing.T) {
			client := &EnrollClient{HubOrigin: srv.URL, ServiceAccountTokenFile: file}
			_, err := client.Enroll(context.Background(), EnrollRequest{Name: "prod"})
			if err == nil {
				t.Fatal("Enroll succeeded with an unusable token file")
			}
			got := enrollJoinStatus(err, srv.URL, true)
			if got.Phase != JoinServiceAccountTokenRejected || got.Refusal != RefusalTokenFile {
				t.Fatalf("join status = %+v, want the token-file refusal", got)
			}
		})
	}
	if calls != 0 {
		t.Fatalf("the Hub got %d calls; an unreadable token must not be sent", calls)
	}
}
