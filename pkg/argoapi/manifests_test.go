package argoapi

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestArgoRevisionManifests(t *testing.T) {
	sha := strings.Repeat("a", 40)
	for _, tc := range []struct {
		name, body string
		count      int
		rejected   bool
	}{
		{"aggregate response", `{"manifests":["one", "two"]}`, 2, false},
		{"empty aggregate", "{}", 0, false},
		{"explicit empty", `{"manifests":[]}`, 0, false},
		{"repo-server response", fmt.Sprintf(`{"revision":%q,"manifests":["one"]}`, sha), 1, false},
		{"different revision", `{"revision":"other","manifests":["one"]}`, 0, true},
		{"invalid", "null", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				q := r.URL.Query()
				if r.URL.Path != "/api/v1/applications/example/manifests" || q.Get("appNamespace") != "argocd" || q.Get("project") != "sample" || q.Get("revision") != sha {
					t.Errorf("wrong request %v", r.URL)
				}
				fmt.Fprint(w, tc.body)
			}))
			defer srv.Close()
			res, err := New(Options{BaseURL: srv.URL}).RevisionManifests(t.Context(), ApplicationQuery{AppName: "example", AppNamespace: "argocd", Project: "sample"}, sha)
			if (err != nil) != tc.rejected || len(res) != tc.count {
				t.Errorf("result=%v err=%v", res, err)
			}
		})
	}
}

func TestArgoApplicationGeneration(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/applications/demo" || r.URL.Query().Get("appNamespace") != "argocd" || r.URL.Query().Get("project") != "prod" || r.URL.Query().Get("fields") != "metadata.uid,metadata.generation" {
			t.Errorf("wrong request URL %v", r.URL)
		}
		fmt.Fprint(w, `{"metadata":{"uid":"app-uid","generation":7}}`)
	}))
	defer srv.Close()
	uid, generation, err := New(Options{BaseURL: srv.URL}).ApplicationGeneration(t.Context(), ApplicationQuery{AppName: "demo", AppNamespace: "argocd", Project: "prod"})
	if err != nil || uid != "app-uid" || generation != 7 {
		t.Errorf("identity=(%s,%d), err=%v", uid, generation, err)
	}
}

func TestArgoApplicationRenderIdentityAndContextTimeout(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/applications/demo" || r.URL.Query().Get("appNamespace") != "argocd" || r.URL.Query().Get("project") != "prod" {
			t.Errorf("wrong request URL %v", r.URL)
		}
		if got := r.URL.Query().Get("fields"); got != "metadata.uid,spec.project,spec.source,spec.sources,spec.sourceHydrator,spec.destination" {
			t.Errorf("unexpected fields=%q", got)
		}
		fmt.Fprint(w, `{"metadata":{"uid":"app-uid"},"spec":{"project":"prod","source":{"repoURL":"https://git.example/repo","helm":{"valuesObject":{"replicaCount":3,"ratio":1.5}}}}}`)
	}))
	defer srv.Close()
	c := New(Options{BaseURL: srv.URL})
	if c.hc.Timeout == 0 {
		t.Fatal("expected default non-zero timeout on base client")
	}
	ctxClient := c.WithContextTimeout()
	if ctxClient.hc.Timeout != 0 {
		t.Fatalf("expected WithContextTimeout to clear http.Client.Timeout, got %v", ctxClient.hc.Timeout)
	}
	if c.hc.Timeout == 0 {
		t.Fatal("WithContextTimeout must not mutate base client timeout")
	}
	uid, spec, err := ctxClient.ApplicationRenderIdentity(t.Context(), ApplicationQuery{AppName: "demo", AppNamespace: "argocd", Project: "prod"})
	if err != nil || uid != "app-uid" || spec["project"] != "prod" {
		t.Fatalf("identity=(%q, %+v), err=%v", uid, spec, err)
	}
	vals := spec["source"].(map[string]any)["helm"].(map[string]any)["valuesObject"].(map[string]any)
	if count, ok := vals["replicaCount"].(int64); !ok || count != 3 {
		t.Fatalf("expected integer replicaCount preserved as int64(3), got %T(%v)", vals["replicaCount"], vals["replicaCount"])
	}
	if ratio, ok := vals["ratio"].(float64); !ok || ratio != 1.5 {
		t.Fatalf("expected float ratio preserved as float64(1.5), got %T(%v)", vals["ratio"], vals["ratio"])
	}
}
