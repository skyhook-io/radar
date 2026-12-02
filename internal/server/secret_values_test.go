package server

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
)

// Radar's cache holds Secrets as its own identity, so in constrained mode a
// Secret's values are served only where the ceiling allows reading Secrets;
// elsewhere the keys stay, the rows stay, and the detail says why.
func TestSecretValuesFollowTheCeiling(t *testing.T) {
	for _, allowed := range []bool{false, true} {
		useHelmReleaseSecretCluster(t, "H4sIpayload")
		setConstrainedImpersonation(t)
		prev := k8s.SetTestConfig(refusingAPIServer(t, allowed))
		t.Cleanup(func() { k8s.SetTestConfig(prev) })
		env := newAuthTestServer(t)
		perms := &auth.UserPermissions{AllowedNamespaces: []string{"default"}}
		perms.SetCanI("list", "", "secrets", "default", true)
		perms.SetCanI("get", "", "secrets", "default", true)
		env.srv.seedUserPerms("alice", nil, perms)

		decode := func(path string, into any) {
			t.Helper()
			resp := env.authGet(t, path, "alice", "")
			defer resp.Body.Close()
			if resp.StatusCode != http.StatusOK {
				t.Fatalf("allowed=%v %s: status %d", allowed, path, resp.StatusCode)
			}
			if err := json.NewDecoder(resp.Body).Decode(into); err != nil {
				t.Fatal(err)
			}
		}
		wantValue := func(where string, data map[string]*string) {
			t.Helper()
			value, ok := data["password"]
			if !ok {
				t.Fatalf("allowed=%v %s: the key is gone: %v", allowed, where, data)
			}
			if got := value != nil && *value != ""; got != allowed {
				t.Fatalf("allowed=%v %s: value served = %v", allowed, where, got)
			}
		}

		var list struct {
			Items []secretRow `json:"items"`
		}
		decode("/api/resources/secrets?namespaces=default", &list)
		found := false
		for _, row := range list.Items {
			if row.Metadata.Name == "app-config" {
				found = true
				wantValue("list", row.Data)
			}
		}
		if !found || len(list.Items) != 2 {
			t.Fatalf("allowed=%v: the list changed: %+v", allowed, list.Items)
		}

		var detail struct {
			Resource struct {
				Data map[string]*string `json:"data"`
			} `json:"resource"`
			Withheld *struct {
				ErrorCode string `json:"error_code"`
				Error     string `json:"error"`
				Ceiling   struct {
					Capabilities []string `json:"capabilities"`
					Namespace    string   `json:"namespace"`
				} `json:"ceiling"`
			} `json:"secretValuesWithheld"`
		}
		decode("/api/resources/secrets/default/app-config", &detail)
		wantValue("detail", detail.Resource.Data)
		if allowed {
			if detail.Withheld != nil {
				t.Fatalf("values served but marked withheld: %+v", detail.Withheld)
			}
			continue
		}
		w := detail.Withheld
		if w == nil || w.ErrorCode != k8s.ErrorCodeRadarCeiling || w.Error != k8s.RadarCeilingMessage+": needs secrets in default." || len(w.Ceiling.Capabilities) != 1 || w.Ceiling.Capabilities[0] != "secrets" || w.Ceiling.Namespace != "default" {
			t.Fatalf("withheld = %+v", w)
		}
	}
}
