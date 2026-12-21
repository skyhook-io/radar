package k8s

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

// installAllowAllClient installs a fresh connection whose apiserver allows
// every access review, so only policy can turn a capability off.
func installAllowAllClient(t *testing.T) {
	t.Helper()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var review map[string]any
		if err := json.NewDecoder(r.Body).Decode(&review); err != nil {
			http.Error(w, "bad review", http.StatusBadRequest)
			return
		}
		review["status"] = map[string]any{"allowed": true}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(review)
	}))
	t.Cleanup(server.Close)
	// No client-side throttle: the checks send dozens of reviews at once.
	client, err := kubernetes.NewForConfig(&rest.Config{Host: server.URL, QPS: -1, ContentConfig: rest.ContentConfig{ContentType: "application/json"}})
	if err != nil {
		t.Fatal(err)
	}
	clientMu.Lock()
	previous := installedConn.Load()
	installedConn.Store(installedConnectionLocked(nil, &sharedKubernetesClients{clientset: client}))
	clientMu.Unlock()
	t.Cleanup(func() {
		clientMu.Lock()
		installedConn.Store(previous)
		clientMu.Unlock()
	})
}

// With Secret collection off, Helm writes made as Radar's own identity can't
// store releases, so its capabilities say no Helm writes whatever its RBAC
// allows. A signed-in person writes as themselves and keeps their grant.
func TestHelmWriteCapabilityWithSecretCollectionDisabled(t *testing.T) {
	for _, tc := range []struct {
		name         string
		disabled     bool
		wantOwnWrite bool
	}{
		{name: "auto", wantOwnWrite: true},
		{name: "none", disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			previous := ForceDisableSecretCollection
			ForceDisableSecretCollection = tc.disabled
			t.Cleanup(func() { ForceDisableSecretCollection = previous })
			installAllowAllClient(t)

			caps, err := CheckCapabilities(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if caps.HelmWrite != tc.wantOwnWrite || !caps.Exec {
				t.Fatalf("Radar's own capabilities: helmWrite=%v exec=%v, want helmWrite=%v exec=true", caps.HelmWrite, caps.Exec, tc.wantOwnWrite)
			}
			nsCaps, err := CheckNamespaceCapabilities(t.Context(), "team-a")
			if err != nil {
				t.Fatal(err)
			}
			if nsCaps.HelmWrite != tc.wantOwnWrite || nsCaps.Errors.HelmWrite || !nsCaps.Logs {
				t.Fatalf("Radar's own namespace capabilities: helmWrite=%v errored=%v logs=%v, want helmWrite=%v", nsCaps.HelmWrite, nsCaps.Errors.HelmWrite, nsCaps.Logs, tc.wantOwnWrite)
			}

			userCaps, err := CheckCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "alice"})
			if err != nil {
				t.Fatal(err)
			}
			if !userCaps.HelmWrite {
				t.Fatal("a signed-in person's Helm write capability changed with Secret collection")
			}
			userNSCaps, err := CheckNamespaceCapabilitiesForUser(t.Context(), &pkgauth.User{Username: "alice"}, "team-a")
			if err != nil {
				t.Fatal(err)
			}
			if !userNSCaps.HelmWrite {
				t.Fatal("a signed-in person's namespace Helm write capability changed with Secret collection")
			}
		})
	}
}

func TestHelmWriteAvailable(t *testing.T) {
	previousHelm, previousSecrets := ForceDisableHelmWrite, ForceDisableSecretCollection
	t.Cleanup(func() { ForceDisableHelmWrite, ForceDisableSecretCollection = previousHelm, previousSecrets })
	for _, tc := range []struct {
		disableHelm, disableSecrets, authEnabled, want bool
	}{
		{want: true},
		{authEnabled: true, want: true},
		{disableSecrets: true},
		{disableSecrets: true, authEnabled: true, want: true},
		{disableHelm: true},
		{disableHelm: true, authEnabled: true},
	} {
		ForceDisableHelmWrite, ForceDisableSecretCollection = tc.disableHelm, tc.disableSecrets
		if got := HelmWriteAvailable(tc.authEnabled); got != tc.want {
			t.Errorf("disable-helm-write=%v secret-access-none=%v auth=%v: got %v, want %v", tc.disableHelm, tc.disableSecrets, tc.authEnabled, got, tc.want)
		}
	}
}

// In user-token mode the radar:* groups live in HubGroups, apart from the
// Kubernetes groups the access review sends. An exempt owner keeps Helm
// writes in a blocked namespace, a member on the same Kubernetes identity
// doesn't, and neither verdict is served from the other's cache entry.
func TestUserTokenHubGroupsDecideBlockedHelmWrite(t *testing.T) {
	installAllowAllClient(t)
	t.Cleanup(SetTestBlockedNamespaces("", "", BlockedNamespacesConfig{Enabled: true, Namespaces: []string{"radar"}, ExemptGroups: []string{"radar:owner"}}))
	k8sGroups := []string{"system:authenticated"}
	owner := &pkgauth.User{Username: "alice", Groups: k8sGroups, Token: "t", HubGroups: []string{"radar:owner"}}
	member := &pkgauth.User{Username: "alice", Groups: k8sGroups, Token: "t", HubGroups: []string{"radar:member"}}

	for _, tc := range []struct {
		name string
		user *pkgauth.User
		want bool
	}{
		{"owner", owner, true},
		{"member", member, false},
		{"owner again", owner, true},
	} {
		caps, err := CheckNamespaceCapabilitiesForUser(t.Context(), tc.user, "radar")
		if err != nil {
			t.Fatal(err)
		}
		if caps.HelmWrite != tc.want {
			t.Fatalf("%s: helmWrite=%v, want %v", tc.name, caps.HelmWrite, tc.want)
		}
	}
}
