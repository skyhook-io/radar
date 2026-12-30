package server

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/envresolve"
)

func TestPodEnvironmentSecretsInProtectedNamespaces(t *testing.T) {
	const (
		password = "env-protection-password"
		token    = "env-protection-token"
	)
	pod := func(ns string) *corev1.Pod {
		return &corev1.Pod{
			TypeMeta:   metav1.TypeMeta{Kind: "Pod", APIVersion: "v1"},
			ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "api"},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "app",
				Env: []corev1.EnvVar{{
					Name:      "PASSWORD",
					ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "db"}, Key: "password"}},
				}},
				EnvFrom: []corev1.EnvFromSource{{SecretRef: &corev1.SecretEnvSource{LocalObjectReference: corev1.LocalObjectReference{Name: "bulk"}}}},
			}}},
		}
	}
	secrets := map[string]map[string][]byte{
		"db":   {"password": []byte(password)},
		"bulk": {"TOKEN": []byte(token)},
	}

	var mu sync.Mutex
	var secretReads []string
	setupTypedAndDynamicK8sRoundTripStub(t, func(r *http.Request) (*http.Response, error) {
		w := httptest.NewRecorder()
		w.Header().Set("Content-Type", "application/json")
		parts := strings.Split(r.URL.Path, "/")
		if r.Method == http.MethodGet && len(parts) == 7 && parts[3] == "namespaces" {
			ns, resource, name := parts[4], parts[5], parts[6]
			switch {
			case resource == "pods" && name == "api":
				_ = json.NewEncoder(w).Encode(pod(ns))
				return w.Result(), nil
			case resource == "secrets" && secrets[name] != nil:
				mu.Lock()
				secretReads = append(secretReads, ns+"/"+name)
				mu.Unlock()
				_ = json.NewEncoder(w).Encode(&corev1.Secret{TypeMeta: metav1.TypeMeta{Kind: "Secret", APIVersion: "v1"},
					ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Data: secrets[name]})
				return w.Result(), nil
			}
		}
		t.Errorf("Radar asked the API server for %s %s", r.Method, r.URL.Path)
		w.WriteHeader(http.StatusNotFound)
		return w.Result(), nil
	})
	readsIn := func(ns string) []string {
		mu.Lock()
		defer mu.Unlock()
		var out []string
		for _, read := range secretReads {
			if strings.HasPrefix(read, ns+"/") {
				out = append(out, read)
			}
		}
		return out
	}

	env := newAuthTestServer(t)
	environment := func(ns, user, group string) (int, string) {
		t.Helper()
		resp := env.authGet(t, "/api/pods/"+ns+"/api/environment", user, group)
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	reveal := func(ns, user, group, variable string) (int, string) {
		t.Helper()
		resp := env.authPost(t, "/api/pods/"+ns+"/api/environment/reveal", user, group, `{"container":"app","variable":"`+variable+`"}`)
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		return resp.StatusCode, string(raw)
	}
	revealed := func(raw string) string {
		var body podEnvironmentRevealResponse
		_ = json.Unmarshal([]byte(raw), &body)
		return body.Value
	}

	t.Run("members and owners", func(t *testing.T) {
		t.Cleanup(k8s.SetTestProtectedNamespace("http://apiserver.test", "radar"))
		for _, person := range []struct{ user, group string }{{"mia", "radar:member"}, {"otto", "radar:owner"}} {
			const ns = "radar"
			code, raw := environment(ns, person.user, person.group)
			if code != http.StatusOK {
				t.Errorf("%s environment in %s = %d %s, want 200", person.group, ns, code, raw)
			}
			if strings.Contains(raw, password) || strings.Contains(raw, token) {
				t.Errorf("%s environment in %s shows a Secret value: %s", person.group, ns, raw)
			}
			if states := secretRowStates(t, raw); states["PASSWORD"] != envresolve.ValueDenied || states["* (Secret/bulk)"] != envresolve.ValueDenied {
				t.Errorf("%s environment in %s: Secret rows = %v, want PASSWORD and Secret/bulk denied", person.group, ns, states)
			}
			if !strings.Contains(raw, "Blocked in Radar: you can't read Secrets in namespace") {
				t.Errorf("%s environment in %s doesn't say why the Secrets are withheld: %s", person.group, ns, raw)
			}
			for _, variable := range []string{"PASSWORD", "TOKEN"} {
				code, raw := reveal(ns, person.user, person.group, variable)
				if code == http.StatusOK || strings.Contains(raw, password) || strings.Contains(raw, token) {
					t.Errorf("%s reveal of %s in %s = %d %s, want refused with no value", person.group, variable, ns, code, raw)
				}
			}
			if _, raw := reveal(ns, person.user, person.group, "PASSWORD"); !strings.Contains(raw, "Blocked in Radar") {
				t.Errorf("%s reveal of PASSWORD in %s doesn't say why it was refused: %s", person.group, ns, raw)
			}
			if reads := readsIn(ns); len(reads) != 0 {
				t.Errorf("%s in %s: Secret reads reached the API server: %v", person.group, ns, reads)
			}
			// An unprotected namespace is unaffected.
			if code, raw := environment("shop", person.user, person.group); code != http.StatusOK || strings.Contains(raw, password) || strings.Contains(raw, token) {
				t.Errorf("%s environment in shop = %d %s, want 200 with values masked", person.group, code, raw)
			} else if states := secretRowStates(t, raw); states["PASSWORD"] != envresolve.ValueMasked || states["TOKEN"] != envresolve.ValueMasked {
				t.Errorf("%s environment in shop: Secret rows = %v, want PASSWORD and TOKEN masked", person.group, states)
			}
			if code, raw := reveal("shop", person.user, person.group, "PASSWORD"); code != http.StatusOK || revealed(raw) != password {
				t.Errorf("%s reveal of PASSWORD in shop = %d %s, want the value", person.group, code, raw)
			}
			if code, raw := reveal("shop", person.user, person.group, "TOKEN"); code != http.StatusOK || revealed(raw) != token {
				t.Errorf("%s reveal of TOKEN in shop = %d %s, want the value", person.group, code, raw)
			}
		}
		if len(readsIn("shop")) == 0 {
			t.Error("no Secret read reached the API server in shop")
		}
	})

}

// secretRowStates returns the state of each Secret-backed row in an
// environment response, by row name.
func secretRowStates(t *testing.T, raw string) map[string]envresolve.ValueState {
	t.Helper()
	var body envresolve.PodEnvironment
	if err := json.Unmarshal([]byte(raw), &body); err != nil {
		t.Fatalf("decode environment: %v: %s", err, raw)
	}
	out := map[string]envresolve.ValueState{}
	for _, c := range body.Containers {
		for _, row := range c.Rows {
			if row.Sensitive {
				out[row.Name] = row.State
			}
		}
	}
	return out
}
