package server

import (
	"bytes"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
)

func TestSecretRevealRequiresHumanCaller(t *testing.T) {
	s := &Server{}
	s.cloudConnectCfg.CloudTunnelConfigured = true
	for _, user := range []*auth.User{nil, {Username: "  "}, {Username: "system:anonymous"}, {Username: "alice", System: true}} {
		req := httptest.NewRequest(http.MethodPost, "/", nil)
		if user != nil {
			req = req.WithContext(auth.ContextWithUser(req.Context(), user))
		}
		w := httptest.NewRecorder()
		if s.allowSecretReveal(w, req, &auth.AuditActionDetails{}) {
			t.Fatal("accepted a missing, reserved or background identity")
		}
		if user == nil {
			if w.Code != 401 || !strings.Contains(w.Body.String(), `"code":"identity_required"`) {
				t.Errorf("missing identity response %d %s", w.Code, w.Body.String())
			}
		} else if w.Code != 403 {
			t.Errorf("expected forbidden, got %d", w.Code)
		}
	}
}

func TestSecretReveal(t *testing.T) {
	for _, mode := range []string{"live", "cached"} {
		t.Run(mode, func(t *testing.T) {
			env := newAuthTestServer(t)
			secret := opaqueSecrets("alpha", "db")[0]
			secret.UID = "id"
			secret.ResourceVersion = "7"
			secret.Data["other"] = []byte("unrelated")
			if mode == "live" {
				useUncollectedSecrets(t, "alpha")
			} else {
				useTestResourceCache(t, fake.NewClientset(&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "alpha"}}, &secret))
			}
			api := serveSecretAPI(t, map[string][]corev1.Secret{"alpha": {secret}})
			seedSecretReader(env, "alice", []string{"alpha"}, "alpha")
			seedSecretReader(env, "bob", []string{"alpha"})
			const path = "/api/secrets/alpha/db/reveal"
			const single = `{"uid":"id","resourceVersion":"7","key":"password"}`
			const all = `{"uid":"id","resourceVersion":"7","all":true}`
			var output bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&output)
			defer log.SetOutput(previous)
			check := func(user, body string, status int) map[string]string {
				t.Helper()
				resp := env.authPost(t, path, user, "", body)
				defer resp.Body.Close()
				b, err := io.ReadAll(resp.Body)
				if err != nil || resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" {
					t.Fatalf("%s status %d, want %d (error %v)", user, resp.StatusCode, status, err)
				}
				if status != 200 {
					if bytes.Contains(b, []byte("aHVudGVyMg==")) {
						t.Fatal("error included value")
					}
					return nil
				}
				var data map[string]string
				if err := json.Unmarshal(b, &data); err != nil {
					t.Fatal(err)
				}
				return data
			}
			check("bob", all, 403)
			check("alice", `{}`, 400)
			check("alice", strings.Replace(single, "{", `{"all":true,`, 1), 400)
			if len(api.recorded()) != 0 {
				t.Fatal("unexpected read before authorization")
			}
			if got := check("alice", single, 200); len(got) != 1 || got["password"] != "aHVudGVyMg==" {
				t.Fatal("expected only the requested key")
			}
			if got := check("alice", all, 200); len(got) != 2 || got["other"] != "dW5yZWxhdGVk" {
				t.Fatal("expected both values")
			}
			check("alice", strings.Replace(single, "password", "missing", 1), 404)
			check("alice", strings.Replace(single, "7", "6", 1), 409)
			check("alice", strings.Replace(single, `"id"`, `"old"`, 1), 409)
			if len(api.recorded()) != 5 {
				t.Fatal("expected a fresh read for each authorized attempt")
			}
			for _, req := range api.recorded() {
				if req.user != "alice" {
					t.Fatal("wrong Kubernetes identity")
				}
			}
			for i := 0; i < 5; i++ {
				check("alice", single, 200)
			}
			check("alice", all, 429)
			envRead := env.authPost(t, "/api/pods/alpha/api/environment/reveal", "alice", "", `{"container":"api","variable":"PASSWORD"}`)
			envRead.Body.Close()
			if envRead.StatusCode != 429 {
				t.Fatalf("pod environment reveal did not share the limit: %d", envRead.StatusCode)
			}
			seedSecretReader(env, "carol", []string{"alpha"}, "alpha")
			check("carol", all, 200)
			logged := output.String()
			for _, want := range []string{`action="reveal-secret"`, `outcome="success"`, `outcome="denied"`, `outcome="rate-limited"`, `source="full"`} {
				if !strings.Contains(logged, want) {
					t.Errorf("audit missing %s", want)
				}
			}
			if strings.Contains(logged, "hunter2") || strings.Contains(logged, "aHVudGVyMg==") {
				t.Error("logged a credential")
			}
		})
	}
}

func TestSecretRevealLocal(t *testing.T) {
	useHelmReleaseSecretCluster(t, "H4sIpayload")
	resp, err := http.Post(testServer.URL+"/api/secrets/default/"+helmSecretTestName+"/reveal", "application/json", strings.NewReader(`{"uid":"uid-web-v3","resourceVersion":"7","key":"release"}`))
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("local reveal status %d", resp.StatusCode)
	}
}
