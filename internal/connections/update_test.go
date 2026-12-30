package connections

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/config"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/argoapi"
	"github.com/skyhook-io/radar/pkg/opencost"
	"github.com/skyhook-io/radar/pkg/prom"
)

func setupResolver(t *testing.T) (*Resolver, k8s.ProfileTarget, k8s.ProfileTarget) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("USERPROFILE", t.TempDir())
	a := k8s.ProfileTarget{Binding: "a", Context: "development", Source: "/kube/a", InFileName: "dev", Fingerprint: "target-a", ClientGeneration: 1}
	b := k8s.ProfileTarget{Binding: "b", Context: "staging", Source: "/kube/b", InFileName: "staging", Fingerprint: "target-b", ClientGeneration: 2}
	return NewResolver(&config.ProfileStore{Path: filepath.Join(t.TempDir(), "clusters.json")}, a, nil), a, b
}

func apply(t *testing.T, r *Resolver, target k8s.ProfileTarget, req Update) Selection {
	t.Helper()
	req.Target = target
	req.Revision = r.Resolve(target, req.Kind, false).View.Revision
	if req.Action == "reconfirm" {
		req.Revisions = map[config.Integration]string{}
		for _, kind := range req.Kinds {
			req.Revisions[kind] = r.Resolve(target, kind, false).View.Revision
		}
	}
	if req.Action == "copy" || req.Action == "forget" {
		file, _, _ := r.Store.Read()
		req.SourceRevision = r.integrationRevision(file, req.Kind, req.Binding)
	}
	pending, err := r.Prepare(target, req)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Commit(context.Background(), pending); err != nil {
		t.Fatal(err)
	}
	return r.Resolve(target, req.Kind, true)
}

func stringPtr(s string) *string { return &s }

func TestDiscoveryStoresNoEmptyConnectionOrTarget(t *testing.T) {
	r, target, _ := setupResolver(t)
	for _, kind := range config.IntegrationKinds {
		apply(t, r, target, Update{Kind: kind, Action: "save", URL: stringPtr("")})
	}
	file, _, err := r.Store.Read()
	if err != nil {
		t.Fatal(err)
	}
	for kind, settings := range file.Profiles[target.Binding].Integrations {
		if settings.Prometheus != nil || settings.ArgoCD != nil || settings.Kubecost != nil || settings.Target != "" || settings.Identity != nil || settings.Mode != "" {
			t.Fatalf("discovery retained empty configuration for %s: %+v", kind, settings)
		}
		if selected := r.Resolve(target, kind, false); selected.Err != nil || selected.View.Mode != "auto" {
			t.Fatalf("discovery not restored for %s: %+v", kind, selected.View)
		}
	}
}

func TestPreviousNoticeDismissalKeepsOffersAndDrafts(t *testing.T) {
	r, target, other := setupResolver(t)
	_, err := config.Update(func(c *config.Config) {
		c.PrometheusURL = "https://metrics.example"
		c.ArgoCDURL = "https://argo.example"
		c.KubecostURL = "https://cost.example"
	})
	if err != nil {
		t.Fatal(err)
	}
	before := r.Resolve(other, config.IntegrationMetrics, true).View
	if before.Legacy == nil || before.Legacy.NoticeDismissed {
		t.Fatal("missing undismissed offer")
	}
	pending, err := r.Prepare(target, Update{Action: "dismiss_previous_notice"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Commit(context.Background(), pending); err != nil {
		t.Fatal(err)
	}
	restarted := NewResolver(r.Store, target, nil)
	for _, binding := range []k8s.ProfileTarget{target, other} {
		for _, kind := range legacyKinds() {
			offer := restarted.Resolve(binding, kind, true).View.Legacy
			if offer == nil || !offer.NoticeDismissed {
				t.Fatalf("%s offer on %s lost or still reminding: %+v", kind, binding.Binding, offer)
			}
		}
	}
	after := r.Resolve(other, config.IntegrationMetrics, true).View
	if after.Revision != before.Revision {
		t.Fatal("dismissing the notice invalidated an open draft")
	}
	if got := apply(t, r, other, Update{Kind: config.IntegrationMetrics, Action: "adopt", LegacyRevision: after.Legacy.Revision}); got.Settings.URL() == "" {
		t.Fatal("dismissed previous settings could not be imported")
	}
}

func TestSoleContextImportsPreviousSettings(t *testing.T) {
	r, target, other := setupResolver(t)
	_, err := config.Update(func(c *config.Config) {
		c.PrometheusURL = "https://metrics.example"
		c.PrometheusHeaders = map[string]string{"Authorization": "previous-secret"}
		c.ArgoCDToken = "other-context-token"
		c.ArgoCDTokenBinding = other.Binding
		c.CostSource = "prometheus"
	})
	if err != nil {
		t.Fatal(err)
	}
	imported, err := r.ImportLegacyForSoleContext(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(imported, []config.Integration{config.IntegrationMetrics, config.IntegrationCost}) {
		t.Fatalf("imported %v", imported)
	}
	metrics := r.Resolve(target, config.IntegrationMetrics, false)
	if metrics.Err != nil || metrics.Settings.Prometheus.URL != "https://metrics.example" || metrics.Settings.Prometheus.Headers["Authorization"] != "previous-secret" {
		t.Fatalf("metrics not imported: %+v %v", metrics.Settings.Prometheus, metrics.Err)
	}
	if got := r.Resolve(target, config.IntegrationArgoCD, false); got.View.State != "auto" || got.Settings.ArgoCD.Token != "" {
		t.Fatal("imported another context's discovery token")
	}
	if got := r.Resolve(target, config.IntegrationCost, false).Settings.EffectiveMode(config.IntegrationCost); got != "prometheus" {
		t.Fatalf("cost source %q", got)
	}
	file, _, _ := r.Store.Read()
	if !file.Imported[config.IntegrationMetrics] || file.Imported[config.IntegrationCost] {
		t.Fatal("URL-less settings must stay importable elsewhere")
	}
	if _, err := r.Store.Update(context.Background(), r.Resolve(target, config.IntegrationCost, false).fileRevision, func(f *config.ClusterProfiles) error {
		return f.RemoveSettings(target.Binding, config.IntegrationCost)
	}); err != nil {
		t.Fatal(err)
	}
	if again, err := r.ImportLegacyForSoleContext(context.Background(), target); err != nil || len(again) != 0 {
		t.Fatalf("removed settings came back on restart: %v %v", again, err)
	}
}

func TestSoleContextImportSkipsLaunchOverride(t *testing.T) {
	_, target, _ := setupResolver(t)
	r := NewResolver(&config.ProfileStore{Path: filepath.Join(t.TempDir(), "clusters.json")}, target, map[config.Integration]Bundle{
		config.IntegrationMetrics: {Settings: config.IntegrationSettings{Prometheus: &prom.Connection{URL: "https://launch.example"}}},
	})
	if _, err := config.Update(func(c *config.Config) { c.PrometheusURL = "https://metrics.example" }); err != nil {
		t.Fatal(err)
	}
	if imported, err := r.ImportLegacyForSoleContext(context.Background(), target); err != nil || len(imported) != 0 {
		t.Fatalf("imported over a launch override: %v %v", imported, err)
	}
}

func TestCopyEditAndCredentialLifecycle(t *testing.T) {
	r, a, b := setupResolver(t)
	apply(t, r, a, Update{Kind: config.IntegrationMetrics, Action: "save", URL: stringPtr("https://metrics.example"), Headers: []prom.HeaderOperation{{Key: "Authorization", Action: "set", Value: "opaque-test-credential"}, {Key: "X-Scope-OrgID", Action: "set", Value: "tenant-a"}}})
	second := apply(t, r, b, Update{Kind: config.IntegrationMetrics, Action: "copy", Binding: a.Binding})
	if second.Settings.Prometheus.Headers["Authorization"] != "opaque-test-credential" {
		t.Fatal("reuse lost credential or assignment")
	}
	data, _ := json.Marshal(second.View)
	if strings.Contains(string(data), "opaque-test-credential") || strings.Contains(string(data), "tenant-a") {
		t.Fatal("view exposed credentials")
	}
	_, err := r.Prepare(b, Update{Target: b, Kind: config.IntegrationMetrics, Action: "save", Revision: second.View.Revision, URL: stringPtr("https://metrics.example/changed")})
	if err != nil {
		t.Fatal("independent edit rejected")
	}
	customized := apply(t, r, b, Update{Kind: config.IntegrationMetrics, Action: "save", Headers: []prom.HeaderOperation{{Key: "X-Scope-OrgID", Action: "set", Value: "tenant-b"}}})
	if customized.Settings.Prometheus.Headers["Authorization"] != "opaque-test-credential" {
		t.Fatal("copy did not preserve auth independently")
	}
	if got := r.Resolve(a, config.IntegrationMetrics, false).Settings.Prometheus.Headers["X-Scope-Orgid"]; got != "tenant-a" {
		t.Fatalf("copy changed original tenant: %q", got)
	}
	apply(t, r, b, Update{Kind: config.IntegrationMetrics, Action: "forget", Binding: b.Binding, ConfirmRemoval: true})
	file, _, _ := r.Store.Read()
	if len(file.Profiles) != 1 {
		t.Fatal("removal retained the destination's settings")
	}
}

func TestCopyIsolationAndNextOperationRefresh(t *testing.T) {
	r, a, b := setupResolver(t)
	first := apply(t, r, a, Update{Kind: config.IntegrationMetrics, Action: "save", URL: stringPtr("https://metrics.example")})
	pending, err := r.Prepare(a, Update{Target: a, Kind: config.IntegrationMetrics, Action: "save", Revision: first.View.Revision, Headers: []prom.HeaderOperation{{Key: "Authorization", Action: "set", Value: "rotated"}}})
	if err != nil {
		t.Fatal(err)
	}
	other := NewResolver(r.Store, b, nil)
	apply(t, other, b, Update{Kind: config.IntegrationMetrics, Action: "copy", Binding: a.Binding})
	if err := r.Commit(context.Background(), pending); !errors.Is(err, config.ErrProfileConflict) {
		t.Fatalf("stale impact accepted: %v", err)
	}
	updated := apply(t, r, a, Update{Kind: config.IntegrationMetrics, Action: "save", Headers: []prom.HeaderOperation{{Key: "Authorization", Action: "set", Value: "rotated"}}})
	if got := other.Resolve(b, config.IntegrationMetrics, false); got.Settings.Prometheus.Headers["Authorization"] != "" || updated.Settings.Prometheus.Headers["Authorization"] != "rotated" {
		t.Fatal("second process did not refresh at resolve")
	}
}

func TestTargetAcceptanceIsPerIntegrationAndDiscoveryNeedsNone(t *testing.T) {
	r, a, _ := setupResolver(t)
	apply(t, r, a, Update{Kind: config.IntegrationMetrics, Action: "save", URL: stringPtr("https://metrics.example")})
	apply(t, r, a, Update{Kind: config.IntegrationArgoCD, Action: "save", URL: stringPtr("https://argo.example"), Secret: &SecretEdit{Action: "set", Value: "token"}})
	a.Fingerprint = "changed"
	if r.Resolve(a, config.IntegrationMetrics, false).Err == nil || r.Resolve(a, config.IntegrationArgoCD, false).Err == nil {
		t.Fatal("changed target activated saved credential")
	}
	if r.Resolve(a, config.IntegrationCost, false).Err != nil {
		t.Fatal("anonymous discovery required target acceptance")
	}
	before, err := os.ReadFile(r.Store.Path)
	if err != nil {
		t.Fatal(err)
	}
	// Only reconfirm may re-stamp a changed target; an ordinary save that keeps
	// the credential would silently send it to the new cluster.
	for _, kind := range []config.Integration{config.IntegrationMetrics, config.IntegrationArgoCD} {
		keep := Update{Target: a, Kind: kind, Action: "save", Revision: r.Resolve(a, kind, false).View.Revision}
		if kind == config.IntegrationArgoCD {
			keep.Secret = &SecretEdit{Action: "keep"}
		}
		if _, err := r.Prepare(a, keep); err == nil {
			t.Fatalf("%s save re-activated paused settings", kind)
		}
	}
	if after, _ := os.ReadFile(r.Store.Path); !bytes.Equal(before, after) {
		t.Fatal("rejected save changed clusters.json")
	}
	apply(t, r, a, Update{Kind: config.IntegrationMetrics, Action: "reconfirm", Kinds: []config.Integration{config.IntegrationMetrics}})
	if r.Resolve(a, config.IntegrationMetrics, false).Err != nil || r.Resolve(a, config.IntegrationArgoCD, false).Err == nil {
		t.Fatal("confirmation affected another integration")
	}
}

func TestDecliningPausedSettingsSwitchesToDiscovery(t *testing.T) {
	r, a, _ := setupResolver(t)
	apply(t, r, a, Update{Kind: config.IntegrationArgoCD, Action: "save", URL: stringPtr("https://argo.example"), Secret: &SecretEdit{Action: "set", Value: "saved-token"}})
	apply(t, r, a, Update{Kind: config.IntegrationCost, Action: "save", URL: stringPtr("https://cost.example"), Secret: &SecretEdit{Action: "set", Value: "key"}, ClusterID: stringPtr("cluster-a")})
	saved, err := r.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(saved, func(entry StoredSettingsView) bool {
		return entry.Integration == config.IntegrationCost && entry.ClusterID == "cluster-a"
	}) {
		t.Fatalf("catalog omits the saved Kubecost cluster ID: %+v", saved)
	}
	a.Fingerprint = "changed"
	for _, kind := range []config.Integration{config.IntegrationArgoCD, config.IntegrationCost} {
		paused := r.Resolve(a, kind, false).View
		if paused.State != "target_changed" {
			t.Fatalf("%s not paused after the target changed: %+v", kind, paused)
		}
		decline := Update{Target: a, Kind: kind, Action: "auto", Revision: paused.Revision}
		if kind == config.IntegrationCost {
			decline.Mode = stringPtr("auto")
		}
		if _, err := r.Prepare(a, decline); err == nil {
			t.Fatalf("%s paused credentials removed without confirmation", kind)
		}
		decline.ConfirmRemoval = true
		got := apply(t, r, a, decline)
		if got.Err != nil || got.View.State != "saved" || got.View.Mode != "auto" || got.View.URL != "" || got.View.SecretSet || got.View.ClusterID != "" {
			t.Fatalf("%s decline did not reset to discovery: err=%v view=%+v", kind, got.Err, got.View)
		}
	}
	file, _, err := r.Store.Read()
	if err != nil {
		t.Fatal(err)
	}
	for kind, settings := range file.Profiles[a.Binding].Integrations {
		if settings.Target != "" || settings.Identity != nil || settings.NeedsTarget() {
			t.Fatalf("declined %s kept the old cluster binding: %+v", kind, settings)
		}
	}
	catalog, err := r.Catalog()
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []config.Integration{config.IntegrationArgoCD, config.IntegrationCost} {
		if !slices.ContainsFunc(catalog, func(entry StoredSettingsView) bool {
			return entry.Binding == a.Binding && entry.Integration == kind && entry.Mode == "auto" && entry.URL == "" && !entry.SecretSet && entry.ClusterID == ""
		}) {
			t.Fatalf("declined %s missing from the catalog as an empty record: %+v", kind, catalog)
		}
	}
}

func TestCostReuseKeepsDestinationMappingAndOriginFence(t *testing.T) {
	r, a, b := setupResolver(t)
	apply(t, r, a, Update{Kind: config.IntegrationCost, Action: "save", URL: stringPtr("https://cost.example"), Secret: &SecretEdit{Action: "set", Value: "key"}, ClusterID: stringPtr("cluster-a")})
	second := apply(t, r, b, Update{Kind: config.IntegrationCost, Action: "copy", Binding: a.Binding})
	if second.Settings.ClusterID != "" {
		t.Fatal("reuse copied source cluster mapping")
	}
	_, err := r.Prepare(b, Update{Target: b, Kind: config.IntegrationCost, Action: "save", Revision: second.View.Revision, URL: stringPtr("https://other.example")})
	if err == nil {
		t.Fatal("fork leaked retained secret to another origin")
	}
	a.Fingerprint = "new-target"
	changed := apply(t, r, a, Update{Kind: config.IntegrationCost, Action: "copy", Binding: b.Binding, ConfirmRemoval: true})
	if changed.Settings.ClusterID != "" {
		t.Fatal("reuse silently accepted old target's cost mapping")
	}
}

func TestLegacyCostAdoptionPreservesSource(t *testing.T) {
	for _, stored := range []string{"prometheus", "kubecost", " Kubecost "} {
		mode := strings.ToLower(strings.TrimSpace(stored))
		t.Run(stored, func(t *testing.T) {
			r, target, _ := setupResolver(t)
			_, err := config.Update(func(c *config.Config) {
				c.CostSource = stored
				if mode == "prometheus" {
					c.KubecostURL = "https://inactive-cost.example"
					c.KubecostAPIKey = "inactive-credential"
					c.KubecostClusterID = "inactive-cluster"
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			offer := r.Resolve(target, config.IntegrationCost, true).View.Legacy
			if offer == nil {
				t.Fatal("missing legacy source offer")
			}
			got := apply(t, r, target, Update{Kind: config.IntegrationCost, Action: "adopt", LegacyRevision: offer.Revision})
			if got.Settings.Mode != mode || got.Settings.Kubecost.APIKey != "" || got.Settings.URL() != "" || got.Settings.ClusterID != "" {
				t.Fatalf("source import changed semantics or retained inactive credentials: %+v", got.Settings)
			}
		})
	}
}

func TestLegacyAdoptionAppliesDraftWithoutLeakingCredentials(t *testing.T) {
	for _, kind := range legacyKinds() {
		t.Run(string(kind), func(t *testing.T) {
			r, target, other := setupResolver(t)
			t.Setenv("RADAR_TEST_IMPORT_TOKEN", "env-secret")
			_, err := config.Update(func(c *config.Config) {
				switch kind {
				case config.IntegrationMetrics:
					c.PrometheusURL = "https://previous.example"
					c.PrometheusHeaders = map[string]string{"Authorization": "secret"}
					c.PrometheusHeadersFromEnv = map[string]string{"X-Tenant": "RADAR_TEST_IMPORT_TOKEN"}
				case config.IntegrationArgoCD:
					c.ArgoCDURL, c.ArgoCDToken = "https://previous.example", "secret"
					c.ArgoCDInsecureTLS = true
				case config.IntegrationCost:
					c.CostSource = "kubecost"
					c.KubecostURL, c.KubecostAPIKey = "https://previous.example", "secret"
					c.KubecostClusterID, c.KubecostClusterIDContext = "development-cost", target.Context
				}
			})
			if err != nil {
				t.Fatal(err)
			}
			offer := r.Resolve(target, kind, true).View.Legacy
			if offer == nil {
				t.Fatal("missing offer")
			}
			serialized, err := json.Marshal(offer)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(serialized), `"secret"`) || strings.Contains(string(serialized), "env-secret") {
				t.Fatal("offer exposed credentials")
			}
			if kind == config.IntegrationArgoCD && !offer.InsecureTLS {
				t.Fatal("missing TLS setting")
			}
			if kind == config.IntegrationCost && (offer.Mode != "kubecost" || offer.ClusterID != "development-cost") {
				t.Fatal("missing cost settings")
			}
			if usesHeaders(kind) && (len(offer.HeaderKeys) != 2 || len(offer.EnvHeaderKeys) != 1) {
				t.Fatal("missing header metadata")
			}
			request := Update{Target: target, Kind: kind, Action: "adopt", Revision: r.Resolve(target, kind, false).View.Revision, LegacyRevision: offer.Revision, URL: stringPtr("https://different.example")}
			if _, err := r.Prepare(target, request); err == nil {
				t.Fatal("retained credentials crossed origins")
			}
			request.URL = stringPtr("https://previous.example/edited")
			request.LegacyRevision = "stale"
			if _, err := r.Prepare(target, request); !errors.Is(err, config.ErrProfileConflict) {
				t.Fatalf("stale import accepted: %v", err)
			}
			request.LegacyRevision = offer.Revision
			if usesHeaders(kind) {
				request.Headers = []prom.HeaderOperation{{Key: "Authorization", Action: "set", Value: "rotated"}}
			} else {
				request.Secret = &SecretEdit{Action: "set", Value: "rotated"}
			}
			got := apply(t, r, target, request)
			if got.Settings.URL() != "https://previous.example/edited" || got.View.Legacy != nil {
				t.Fatal("draft not applied or offer retained")
			}
			switch kind {
			case config.IntegrationMetrics:
				if got.Settings.Prometheus.Headers["Authorization"] != "rotated" {
					t.Fatal("header edit ignored")
				}
				file, _, err := r.Store.Read()
				if err != nil {
					t.Fatal(err)
				}
				if file.Settings(target.Binding, kind).Prometheus.HeadersFromEnv["X-Tenant"] != "RADAR_TEST_IMPORT_TOKEN" {
					t.Fatal("environment reference lost")
				}
			case config.IntegrationArgoCD:
				if got.Settings.ArgoCD.Token != "rotated" {
					t.Fatal("token edit ignored")
				}
			case config.IntegrationCost:
				if got.Settings.Kubecost.APIKey != "rotated" {
					t.Fatal("key edit ignored")
				}
			}
			if r.Resolve(other, kind, true).Settings.URL() != "" {
				t.Fatal("import applied to another cluster")
			}
			legacy, _ := Legacy(kind)
			if legacy.Settings.URL() != "https://previous.example" {
				t.Fatal("import changed global source")
			}
		})
	}
}

func TestLegacyAdoptionOmitsOtherContextsDiscoveryCredentialsAndMapping(t *testing.T) {
	for _, kind := range []config.Integration{config.IntegrationArgoCD, config.IntegrationCost} {
		for _, replace := range []bool{false, true} {
			t.Run(string(kind)+"/url-less/replace="+fmt.Sprint(replace), func(t *testing.T) {
				r, target, other := setupResolver(t)
				_, err := config.Update(func(c *config.Config) {
					if kind == config.IntegrationArgoCD {
						c.ArgoCDToken, c.ArgoCDTokenBinding = "other-secret", other.Binding
						c.ArgoCDInsecureTLS = true
					} else {
						c.CostSource = "kubecost"
						c.KubecostAPIKey, c.KubecostAPIKeyContext = "other-secret", other.Context
						c.KubecostClusterID, c.KubecostClusterIDContext = "other-cluster", other.Context
					}
				})
				if err != nil {
					t.Fatal(err)
				}
				offer := r.Resolve(target, kind, true).View.Legacy
				if offer == nil || offer.SecretSet || offer.ClusterID != "" {
					t.Fatal("offer included another context's values")
				}
				wantErr := "the previous Argo CD token has no server URL"
				if kind == config.IntegrationCost {
					wantErr = "the previous Kubecost API key has no Aggregator URL"
				}
				if offer.Error != wantErr {
					t.Fatalf("offer.Error = %q, want %q", offer.Error, wantErr)
				}
				request := Update{
					Target:         target,
					Kind:           kind,
					Action:         "adopt",
					Revision:       r.Resolve(target, kind, false).View.Revision,
					LegacyRevision: offer.Revision,
				}
				if replace {
					request.Secret = &SecretEdit{Action: "set", Value: "new-secret"}
					if kind == config.IntegrationCost {
						request.ClusterID = stringPtr("new-cluster")
					}
				}
				if _, err := r.Prepare(target, request); err == nil || err.Error() != wantErr {
					t.Fatalf("adopting URL-less legacy credentials = %v, want %q", err, wantErr)
				}
			})
		}
	}

	for _, replace := range []bool{false, true} {
		t.Run("cost/explicit-url/replace="+fmt.Sprint(replace), func(t *testing.T) {
			r, target, other := setupResolver(t)
			_, err := config.Update(func(c *config.Config) {
				c.CostSource = "kubecost"
				c.KubecostURL = "https://cost.example"
				c.KubecostClusterID, c.KubecostClusterIDContext = "other-cluster", other.Context
			})
			if err != nil {
				t.Fatal(err)
			}
			offer := r.Resolve(target, config.IntegrationCost, true).View.Legacy
			if offer == nil || offer.Error != "" || offer.SecretSet || offer.ClusterID != "" {
				t.Fatalf("unexpected offer: %+v", offer)
			}
			request := Update{Kind: config.IntegrationCost, Action: "adopt", LegacyRevision: offer.Revision}
			if replace {
				request.Secret = &SecretEdit{Action: "set", Value: "new-secret"}
				request.ClusterID = stringPtr("new-cluster")
			}
			got := apply(t, r, target, request)
			if replace && (got.Settings.Kubecost.APIKey != "new-secret" || got.Settings.ClusterID != "new-cluster") {
				t.Fatalf("wrong replaced settings: %+v", got.Settings)
			}
			if !replace && (got.Settings.Kubecost.APIKey != "" || got.Settings.ClusterID != "") {
				t.Fatalf("inherited other context's mapping or secret: %+v", got.Settings)
			}
		})
	}
}

func TestIntegrationDraftSurvivesSiblingSave(t *testing.T) {
	r, target, _ := setupResolver(t)
	draft := r.Resolve(target, config.IntegrationMetrics, true)
	argo := apply(t, r, target, Update{Kind: config.IntegrationArgoCD, Action: "save", URL: stringPtr("https://argo.example"), Secret: &SecretEdit{Action: "set", Value: "token"}})
	pending, err := r.Prepare(target, Update{Target: target, Kind: config.IntegrationMetrics, Action: "save", Revision: draft.View.Revision, URL: stringPtr("https://metrics.example")})
	if err != nil {
		t.Fatalf("sibling save invalidated metrics draft: %v", err)
	}
	if err := r.Commit(context.Background(), pending); err != nil {
		t.Fatal(err)
	}
	if got := r.Resolve(target, config.IntegrationArgoCD, false); got.View.Revision != argo.View.Revision || got.Settings.ArgoCD.Token != "token" {
		t.Fatal("metrics save changed Argo settings")
	}
}

func TestIntegrationRevisionRejectsInvisibleCredentialRotation(t *testing.T) {
	for _, kind := range config.IntegrationKinds {
		t.Run(string(kind), func(t *testing.T) {
			r, target, _ := setupResolver(t)
			req := Update{Kind: kind, Action: "save", URL: stringPtr("https://backend.example"), Secret: &SecretEdit{Action: "set", Value: "before"}}
			if usesHeaders(kind) {
				req.Secret = nil
				req.Headers = []prom.HeaderOperation{{Key: "Authorization", Action: "set", Value: "before"}}
			}
			before := apply(t, r, target, req)
			originalRevision := before.View.Revision
			external := NewResolver(r.Store, target, nil)
			if usesHeaders(kind) {
				req.Headers[0].Value = "rotated"
			} else {
				req.Secret.Value = "rotated"
			}
			apply(t, external, target, req)
			after := r.Resolve(target, kind, true)
			if before.View.Revision == after.View.Revision {
				t.Fatal("credential rotation did not change the revision")
			}
			before.View.Revision = after.View.Revision
			oldJSON, _ := json.Marshal(before.View)
			newJSON, _ := json.Marshal(after.View)
			if string(oldJSON) != string(newJSON) {
				t.Fatal("test rotation changed visible fields")
			}
			req.Target, req.Revision = target, originalRevision
			_, err := r.Prepare(target, req)
			if !errors.Is(err, config.ErrProfileConflict) {
				t.Fatalf("stale secret overwrite accepted: %v", err)
			}
		})
	}
}

func TestSiblingWriteDuringProbeRemainsAtomic(t *testing.T) {
	r, target, _ := setupResolver(t)
	before := r.Resolve(target, config.IntegrationMetrics, false)
	pending, err := r.Prepare(target, Update{Target: target, Kind: config.IntegrationMetrics, Action: "save", Revision: before.View.Revision, URL: stringPtr("https://metrics.example")})
	if err != nil {
		t.Fatal(err)
	}
	apply(t, r, target, Update{Kind: config.IntegrationArgoCD, Action: "save", URL: stringPtr("https://argo.example")})
	if err := r.Commit(context.Background(), pending); !errors.Is(err, config.ErrProfileConflict) {
		t.Fatalf("whole-file candidate overwrote sibling save: %v", err)
	}
	if got := r.Resolve(target, config.IntegrationArgoCD, false); got.View.URL != "https://argo.example" {
		t.Fatal("sibling settings were lost")
	}
}

func TestReconfirmChecksEverySelectedIntegrationRevision(t *testing.T) {
	r, target, _ := setupResolver(t)
	apply(t, r, target, Update{Kind: config.IntegrationMetrics, Action: "save", URL: stringPtr("https://metrics.example")})
	apply(t, r, target, Update{Kind: config.IntegrationArgoCD, Action: "save", URL: stringPtr("https://argo.example"), Secret: &SecretEdit{Action: "set", Value: "before"}})
	original := target
	target.Fingerprint = "new-target"
	views := r.ResolveAll(target, true)
	req := Update{Target: target, Kind: config.IntegrationMetrics, Action: "reconfirm", Revision: views[config.IntegrationMetrics].View.Revision, Kinds: []config.Integration{config.IntegrationMetrics, config.IntegrationArgoCD}, Revisions: map[config.Integration]string{config.IntegrationMetrics: views[config.IntegrationMetrics].View.Revision, config.IntegrationArgoCD: views[config.IntegrationArgoCD].View.Revision}}
	apply(t, r, original, Update{Kind: config.IntegrationArgoCD, Action: "save", URL: stringPtr("https://argo.example"), Secret: &SecretEdit{Action: "set", Value: "rotated"}})
	if _, err := r.Prepare(target, req); !errors.Is(err, config.ErrProfileConflict) {
		t.Fatalf("accepted an unseen credential for a new target: %v", err)
	}
	req.Revisions[config.IntegrationArgoCD] = r.Resolve(target, config.IntegrationArgoCD, true).View.Revision
	pending, err := r.Prepare(target, req)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Commit(context.Background(), pending); err != nil {
		t.Fatal(err)
	}
	for _, kind := range req.Kinds {
		if r.Resolve(target, kind, false).Err != nil {
			t.Fatalf("confirmed %s still blocked", kind)
		}
	}
}

func TestIndependentContextDraftSurvivesSameIntegrationSave(t *testing.T) {
	r, a, b := setupResolver(t)
	draft := r.Resolve(a, config.IntegrationMetrics, false)
	apply(t, r, b, Update{Kind: config.IntegrationMetrics, Action: "save", URL: stringPtr("https://b.example")})
	pending, err := r.Prepare(a, Update{Target: a, Kind: config.IntegrationMetrics, Action: "save", Revision: draft.View.Revision, URL: stringPtr("https://a.example")})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Commit(context.Background(), pending); err != nil {
		t.Fatal(err)
	}
	if r.Resolve(b, config.IntegrationMetrics, false).View.URL != "https://b.example" {
		t.Fatal("other cluster overwritten")
	}
}

func TestCopyRejectsChangedSourceAndDoesNotExposeSecrets(t *testing.T) {
	for _, kind := range config.IntegrationKinds {
		t.Run(string(kind), func(t *testing.T) {
			r, a, b := setupResolver(t)
			first := apply(t, r, a, Update{Kind: kind, Action: "save", URL: stringPtr("https://backend.example")})
			request := Update{Target: b, Kind: kind, Action: "copy", Binding: a.Binding, SourceRevision: first.View.Revision, Revision: r.Resolve(b, kind, false).View.Revision}
			edit := Update{Kind: kind, Action: "save", Secret: &SecretEdit{Action: "set", Value: "synthetic-rotated"}}
			if usesHeaders(kind) {
				edit.Secret = nil
				edit.Headers = []prom.HeaderOperation{{Key: "Authorization", Action: "set", Value: "synthetic-rotated"}}
			}
			apply(t, r, a, edit)
			if _, err := r.Prepare(b, request); !errors.Is(err, config.ErrProfileConflict) {
				t.Fatalf("stale source accepted: %v", err)
			}
			copy := apply(t, r, b, Update{Kind: kind, Action: "copy", Binding: a.Binding})

			data, _ := json.Marshal(copy.View)
			if strings.Contains(string(data), "synthetic-rotated") {
				t.Fatal("secret exposed")
			}
		})
	}
}

func TestIndependentFileEntriesStayIsolated(t *testing.T) {
	r, a, b := setupResolver(t)
	apply(t, r, a, Update{Kind: config.IntegrationMetrics, Action: "save", URL: stringPtr("https://backend.example")})
	_, revision, _ := r.Store.Read()
	_, err := r.Store.Update(context.Background(), revision, func(file *config.ClusterProfiles) error {
		assignment := file.Settings(a.Binding, config.IntegrationMetrics)
		assignment.Target = b.Fingerprint
		putSettings(file, b, config.IntegrationMetrics, config.ClusterProfile{}, assignment)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	updated := apply(t, r, b, Update{Kind: config.IntegrationMetrics, Action: "save", URL: stringPtr("https://independent.example")})
	if r.Resolve(a, config.IntegrationMetrics, false).View.URL != "https://backend.example" {
		t.Fatal("edit changed another context")
	}
	if _, err := r.Prepare(b, Update{Target: b, Kind: config.IntegrationMetrics, Action: "rename", Revision: updated.View.Revision}); err == nil {
		t.Fatal("unknown action accepted")
	}
}

func TestCopyEnvironmentReferencesRemainReferences(t *testing.T) {
	r, a, b := setupResolver(t)
	apply(t, r, a, Update{Kind: config.IntegrationMetrics, Action: "save", URL: stringPtr("https://backend.example")})
	_, revision, _ := r.Store.Read()
	_, err := r.Store.Update(context.Background(), revision, func(file *config.ClusterProfiles) error {
		file.Profiles[a.Binding].Integrations[config.IntegrationMetrics].Prometheus.HeadersFromEnv = map[string]string{"Authorization": "RADAR_TEST_COPY_TOKEN"}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("RADAR_TEST_COPY_TOKEN", "")
	if err := os.Unsetenv("RADAR_TEST_COPY_TOKEN"); err != nil {
		t.Fatal(err)
	}
	file, _, _ := r.Store.Read()
	request := Update{Target: b, Kind: config.IntegrationMetrics, Action: "copy", Binding: a.Binding, Revision: r.Resolve(b, config.IntegrationMetrics, false).View.Revision, SourceRevision: r.integrationRevision(file, config.IntegrationMetrics, a.Binding)}
	if _, err := r.Prepare(b, request); err == nil {
		t.Fatal("unresolved environment reference copied")
	}
	t.Setenv("RADAR_TEST_COPY_TOKEN", "synthetic-env-secret")
	apply(t, r, b, request)
	file, _, _ = r.Store.Read()
	stored := file.Profiles[b.Binding].Integrations[config.IntegrationMetrics].Prometheus
	if stored.HeadersFromEnv["Authorization"] != "RADAR_TEST_COPY_TOKEN" || len(stored.Headers) != 0 {
		t.Fatal("resolved secret persisted instead of reference")
	}
}

func TestCopyRequiresConfirmationForDiscoveryCredentials(t *testing.T) {
	r, a, b := setupResolver(t)
	source := apply(t, r, a, Update{Kind: config.IntegrationArgoCD, Action: "save", URL: stringPtr("https://argo.example")})
	if _, err := r.Prepare(b, Update{
		Target:   b,
		Kind:     config.IntegrationArgoCD,
		Action:   "save",
		Revision: r.Resolve(b, config.IntegrationArgoCD, false).View.Revision,
		Secret:   &SecretEdit{Action: "set", Value: "discovery-secret"},
	}); !errors.Is(err, argoapi.ErrTokenRequiresURL) {
		t.Fatalf("URL-less Argo CD save = %v, want ErrTokenRequiresURL", err)
	}
	if _, err := r.Prepare(b, Update{
		Target:   b,
		Kind:     config.IntegrationCost,
		Action:   "save",
		Revision: r.Resolve(b, config.IntegrationCost, false).View.Revision,
		Secret:   &SecretEdit{Action: "set", Value: "discovery-key"},
	}); !errors.Is(err, opencost.ErrAPIKeyRequiresURL) {
		t.Fatalf("URL-less Kubecost save = %v, want ErrAPIKeyRequiresURL", err)
	}

	// Seed a legacy on-disk discovery-credential record on b to verify copy
	// still requires explicit removal confirmation before replacing it.
	file, _, err := r.Store.Read()
	if err != nil {
		t.Fatal(err)
	}
	file.Profiles[b.Binding] = config.ClusterProfile{
		Context: b.Context,
		Integrations: map[config.Integration]config.IntegrationSettings{
			config.IntegrationArgoCD: {
				Target: b.Fingerprint,
				ArgoCD: &argoapi.Connection{Token: "discovery-secret"},
			},
		},
	}
	raw, err := json.Marshal(file)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.Store.Path, raw, 0600); err != nil {
		t.Fatal(err)
	}
	destination := r.Resolve(b, config.IntegrationArgoCD, false)
	if !errors.Is(destination.Err, argoapi.ErrTokenRequiresURL) {
		t.Fatalf("legacy discovery record resolve = %v, want ErrTokenRequiresURL", destination.Err)
	}

	req := Update{Target: b, Kind: config.IntegrationArgoCD, Action: "copy", Binding: a.Binding, SourceRevision: source.View.Revision, Revision: destination.View.Revision}
	if _, err := r.Prepare(b, req); err == nil {
		t.Fatal("discovery credentials replaced without confirmation")
	}
	req.ConfirmRemoval = true
	pending, err := r.Prepare(b, req)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Commit(context.Background(), pending); err != nil {
		t.Fatal(err)
	}
	if got := r.Resolve(b, config.IntegrationArgoCD, false); got.Err != nil || got.Settings.ArgoCD.Token != "" {
		t.Fatalf("old discovery credential survived explicit replacement: err=%v token=%q", got.Err, got.Settings.ArgoCD.Token)
	}
}

func TestCopyDraftEditsAreAtomicAndKeepSourceIndependent(t *testing.T) {
	for _, kind := range config.IntegrationKinds {
		t.Run(string(kind), func(t *testing.T) {
			r, sourceTarget, destinationTarget := setupResolver(t)
			sourceRequest := Update{Kind: kind, Action: "save", URL: stringPtr("https://source.example")}
			if usesHeaders(kind) {
				sourceRequest.Headers = []prom.HeaderOperation{{Key: "Authorization", Action: "set", Value: "source-secret"}, {Key: "X-Scope-OrgID", Action: "set", Value: "source-tenant"}}
			} else {
				sourceRequest.Secret = &SecretEdit{Action: "set", Value: "source-secret"}
			}
			if kind == config.IntegrationCost {
				sourceRequest.ClusterID = stringPtr("source-cluster")
			}
			source := apply(t, r, sourceTarget, sourceRequest)
			destinationRequest := Update{Kind: kind, Action: "save", URL: stringPtr("https://destination.example")}
			if kind == config.IntegrationCost {
				destinationRequest.ClusterID = stringPtr("destination-cluster")
			}
			destination := apply(t, r, destinationTarget, destinationRequest)
			req := Update{Target: destinationTarget, Kind: kind, Action: "copy", Binding: sourceTarget.Binding, SourceRevision: source.View.Revision, Revision: destination.View.Revision, ConfirmRemoval: true, URL: stringPtr("https://source.example/custom")}
			if usesHeaders(kind) {
				req.Headers = []prom.HeaderOperation{{Key: "X-Scope-OrgID", Action: "set", Value: "destination-tenant"}}
			} else {
				req.Secret = &SecretEdit{Action: "set", Value: "destination-secret"}
			}
			pending, err := r.Prepare(destinationTarget, req)
			if err != nil {
				t.Fatal(err)
			}
			if got := r.Resolve(destinationTarget, kind, false); got.Settings.URL() != "https://destination.example" {
				t.Fatal("preparing a copy persisted it before commit")
			}
			if err := r.Commit(context.Background(), pending); err != nil {
				t.Fatal(err)
			}
			copied := r.Resolve(destinationTarget, kind, false)
			if copied.Settings.URL() != "https://source.example/custom" {
				t.Fatal("copy did not apply draft URL independently")
			}
			original := r.Resolve(sourceTarget, kind, false)
			if original.View.Revision != source.View.Revision || original.Settings.URL() != "https://source.example" {
				t.Fatal("copy edited the source")
			}
			switch kind {
			case config.IntegrationMetrics:
				if copied.Settings.Prometheus.Headers["Authorization"] != "source-secret" || copied.Settings.Prometheus.Headers["X-Scope-Orgid"] != "destination-tenant" || original.Settings.Prometheus.Headers["X-Scope-Orgid"] != "source-tenant" {
					t.Fatal("copied header operations were not isolated")
				}
			case config.IntegrationArgoCD:
				if copied.Settings.ArgoCD.Token != "destination-secret" || original.Settings.ArgoCD.Token != "source-secret" {
					t.Fatal("copied token edit was not isolated")
				}
			case config.IntegrationCost:
				if copied.Settings.Kubecost.APIKey != "destination-secret" || original.Settings.Kubecost.APIKey != "source-secret" || copied.Settings.ClusterID != "destination-cluster" {
					t.Fatal("copied API key or destination cluster mapping is incorrect")
				}
			}
			data, _ := json.Marshal(copied.View)
			if strings.Contains(string(data), "source-secret") || strings.Contains(string(data), "destination-secret") || strings.Contains(string(data), "destination-tenant") {
				t.Fatal("copy exposed credentials")
			}
		})
	}
}

func TestCopyDraftRejectsCredentialForwardingAndRaces(t *testing.T) {
	for _, kind := range config.IntegrationKinds {
		t.Run(string(kind), func(t *testing.T) {
			r, a, b := setupResolver(t)
			create := Update{Kind: kind, Action: "save", URL: stringPtr("https://source.example")}
			if usesHeaders(kind) {
				create.Headers = []prom.HeaderOperation{{Key: "Authorization", Action: "set", Value: "source-secret"}}
			} else {
				create.Secret = &SecretEdit{Action: "set", Value: "source-secret"}
			}
			source := apply(t, r, a, create)
			req := Update{Target: b, Kind: kind, Action: "copy", Binding: a.Binding, SourceRevision: source.View.Revision, Revision: r.Resolve(b, kind, false).View.Revision, URL: stringPtr("https://other.example")}
			if _, err := r.Prepare(b, req); err == nil {
				t.Fatal("forwarded a copied credential to a different origin")
			}
			if r.Resolve(b, kind, false).View.State != "auto" {
				t.Fatal("failed copy wrote destination")
			}
			if usesHeaders(kind) {
				req.Headers = []prom.HeaderOperation{{Key: "Authorization", Action: "clear"}}
			} else {
				req.Secret = &SecretEdit{Action: "clear"}
			}
			pending, err := r.Prepare(b, req)
			if err != nil {
				t.Fatal(err)
			}
			apply(t, r, a, Update{Kind: kind, Action: "save", URL: stringPtr("https://source.example/changed")})
			if _, err := r.Prepare(b, req); !errors.Is(err, config.ErrProfileConflict) {
				t.Fatalf("source edit did not invalidate draft: %v", err)
			}
			if err := r.Commit(context.Background(), pending); !errors.Is(err, config.ErrProfileConflict) {
				t.Fatalf("source edit during probe did not prevent commit: %v", err)
			}
		})
	}
}

func lokiHeaders(value string) []prom.HeaderOperation {
	return []prom.HeaderOperation{{Key: "X-Scope-OrgID", Action: "set", Value: value}}
}

func TestLokiSaveWithHeaders(t *testing.T) {
	r, a, _ := setupResolver(t)
	got := apply(t, r, a, Update{Kind: config.IntegrationLoki, Action: "save", URL: stringPtr("http://loki.example:3100"), Headers: lokiHeaders("tenant-a")})
	if got.View.URL != "http://loki.example:3100" || !slices.Equal(got.View.HeaderKeys, []string{"X-Scope-Orgid"}) {
		t.Fatalf("view = %+v", got.View)
	}
	if got.Settings.Loki == nil || got.Settings.Loki.Headers["X-Scope-Orgid"] != "tenant-a" {
		t.Fatalf("resolved headers = %+v", got.Settings.Loki)
	}
	if r.Resolve(a, config.IntegrationMetrics, false).Settings.Prometheus.URL != "" {
		t.Fatal("a Loki save touched metrics")
	}
}

func TestLokiURLChangeKeepingHeadersRefused(t *testing.T) {
	r, a, _ := setupResolver(t)
	apply(t, r, a, Update{Kind: config.IntegrationLoki, Action: "save", URL: stringPtr("http://loki.example:3100"), Headers: lokiHeaders("tenant-a")})
	before, _, _ := r.Store.Read()
	_, err := r.Prepare(a, Update{Target: a, Kind: config.IntegrationLoki, Action: "save", Revision: r.Resolve(a, config.IntegrationLoki, false).View.Revision, URL: stringPtr("http://other.example:3100")})
	if err == nil {
		t.Fatal("a URL change that keeps saved headers was accepted")
	}
	after, _, _ := r.Store.Read()
	if !reflect.DeepEqual(before, after) {
		t.Fatal("refused change altered the file")
	}
}

func TestLokiAutoClearsConnection(t *testing.T) {
	r, a, _ := setupResolver(t)
	apply(t, r, a, Update{Kind: config.IntegrationLoki, Action: "save", URL: stringPtr("http://loki.example:3100")})
	apply(t, r, a, Update{Kind: config.IntegrationLoki, Action: "auto", ConfirmRemoval: true})
	file, _, _ := r.Store.Read()
	if s, ok := file.Profiles[a.Binding].Integrations[config.IntegrationLoki]; ok && s.Loki != nil {
		t.Fatalf("auto kept a Loki connection: %+v", s)
	}
}

func TestLokiCatalogHidesHeaderValues(t *testing.T) {
	r, a, _ := setupResolver(t)
	got := apply(t, r, a, Update{Kind: config.IntegrationLoki, Action: "save", URL: stringPtr("http://loki.example:3100"), Headers: lokiHeaders("tenant-a")})
	data, _ := json.Marshal(got.View)
	if !strings.Contains(string(data), "X-Scope-Orgid") || strings.Contains(string(data), "tenant-a") {
		t.Fatalf("view = %s", data)
	}
}

func usesHeaders(kind config.Integration) bool {
	return kind == config.IntegrationMetrics || kind == config.IntegrationLoki
}

// A Loki connection's errors name Loki, not the Prometheus code it shares.
func TestLokiErrorsNameLoki(t *testing.T) {
	r, a, _ := setupResolver(t)
	_, err := r.Prepare(a, Update{Target: a, Kind: config.IntegrationLoki, Action: "save", Revision: r.Resolve(a, config.IntegrationLoki, false).View.Revision, URL: stringPtr("http://user:pw@loki.example:3100")})
	if err == nil || strings.Contains(err.Error(), "Prometheus") || !strings.Contains(err.Error(), "Loki") {
		t.Fatalf("error = %v", err)
	}
}

// legacyKinds are the integrations that had pre-profile global settings; Loki
// never did, so it has nothing to import.
func legacyKinds() []config.Integration {
	return slices.DeleteFunc(slices.Clone(config.IntegrationKinds), func(k config.Integration) bool { return k == config.IntegrationLoki })
}

// A saved Loki header from an unset variable says Loki, not prometheus.
func TestLokiEnvHeaderErrorNamesLoki(t *testing.T) {
	r, a, _ := setupResolver(t)
	_, err := r.Store.Update(context.Background(), r.Resolve(a, config.IntegrationLoki, false).fileRevision, func(file *config.ClusterProfiles) error {
		file.Profiles[a.Binding] = config.ClusterProfile{Context: a.Context, Integrations: map[config.Integration]config.IntegrationSettings{config.IntegrationLoki: {Loki: &prom.Connection{URL: "http://loki.example:3100", HeadersFromEnv: map[string]string{"X-Scope-OrgID": "RADAR_TEST_UNSET_LOKI_TENANT"}}, Target: a.Fingerprint}}}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got := r.Resolve(a, config.IntegrationLoki, false)
	if got.Err == nil || strings.Contains(strings.ToLower(got.View.Error), "prometheus") || !strings.Contains(got.View.Error, "Loki") {
		t.Fatalf("error = %q", got.View.Error)
	}
}

func TestReplaceSavedCredentialWithoutURL(t *testing.T) {
	for _, kind := range []config.Integration{config.IntegrationArgoCD, config.IntegrationCost} {
		t.Run(string(kind), func(t *testing.T) {
			r, target, _ := setupResolver(t)
			file, _, err := r.Store.Read()
			if err != nil {
				t.Fatal(err)
			}
			old := config.IntegrationSettings{Target: "previous-cluster"}
			if kind == config.IntegrationArgoCD {
				old.ArgoCD = &argoapi.Connection{Token: "old"}
			} else {
				old.Kubecost = &opencost.Connection{APIKey: "old"}
			}
			file.Profiles[target.Binding] = config.ClusterProfile{
				Context:      target.Context,
				Integrations: map[config.Integration]config.IntegrationSettings{kind: old},
			}
			raw, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(r.Store.Path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			before := r.Resolve(target, kind, true)
			if before.Err == nil || before.View.State != "error" || !before.View.SecretSet {
				t.Fatalf("expected an editable error for the saved credential, got %q", before.View.State)
			}
			const endpoint = "https://integration.example"
			apply(t, r, target, Update{Kind: kind, Action: "replace", ConfirmRemoval: true,
				URL: stringPtr(endpoint), Secret: &SecretEdit{Action: "set", Value: "replacement"}})
			got := NewResolver(r.Store, target, nil).Resolve(target, kind, true)
			if got.Err != nil || got.View.State != "saved" || got.View.URL != endpoint || got.Settings.Target != target.Fingerprint {
				t.Fatalf("replacement did not survive restart: %s, err %v", got.View.State, got.Err)
			}
			if kind == config.IntegrationArgoCD && got.Settings.ArgoCD.Token != "replacement" ||
				kind == config.IntegrationCost && got.Settings.Kubecost.APIKey != "replacement" {
				t.Fatal("expected only the replacement credential")
			}
		})
	}
}

func TestCredentialDestinationContract(t *testing.T) {
	const original = "https://metrics.example/old"
	for _, kind := range config.IntegrationKinds {
		t.Run(string(kind), func(t *testing.T) {
			edit := func(settings *config.IntegrationSettings, endpoint, action, value string) error {
				req := Update{Kind: kind, URL: &endpoint}
				if action != "" {
					if usesHeaders(kind) {
						req.Headers = []prom.HeaderOperation{{Key: "Authorization", Action: action, Value: value}}
					} else {
						req.Secret = &SecretEdit{Action: action, Value: value}
					}
				}
				return editSettings(settings, req)
			}
			credential := func(settings config.IntegrationSettings) string {
				switch kind {
				case config.IntegrationMetrics:
					return settings.Prometheus.Headers["Authorization"]
				case config.IntegrationLoki:
					return settings.Loki.Headers["Authorization"]
				case config.IntegrationArgoCD:
					return settings.ArgoCD.Token
				case config.IntegrationCost:
					return settings.Kubecost.APIKey
				default:
					t.Fatal("missing credential contract for " + kind)
					return ""
				}
			}
			var initial config.IntegrationSettings
			if err := edit(&initial, "", "", ""); err != nil {
				t.Fatalf("anonymous discovery: %v", err)
			}
			if err := edit(&initial, original, "set", "saved"); err != nil {
				t.Fatal(err)
			}
			for _, tc := range []struct {
				name, url, action, value, want string
				reject                         bool
			}{
				{"same origin", "https://METRICS.example:443/new", "", "", "saved", false},
				{"scheme", "http://metrics.example", "", "", "", true},
				{"host", "https://other.example", "", "", "", true},
				{"port", "https://metrics.example:8443", "", "", "", true},
				{"keep without endpoint", "", "", "", "", true},
				{"set without endpoint", "  ", "set", "new", "", true},
				{"replace", "https://other.example", "set", "new", "new", false},
				{"remove for discovery", "", "clear", "", "", false},
			} {
				t.Run(tc.name, func(t *testing.T) {
					draft := initial.Clone()
					err := edit(&draft, tc.url, tc.action, tc.value)
					if (err != nil) != tc.reject {
						t.Fatalf("error %v, want refusal %v", err, tc.reject)
					}
					if !tc.reject && (draft.URL() != tc.url || credential(draft) != tc.want) {
						t.Fatal("wrong destination or credential after edit")
					}
				})
			}
		})
	}
}

func TestCopyCostMappingFromInvalidProfile(t *testing.T) {
	for _, state := range []string{"same", "changed", "unknown", "invalid filter"} {
		t.Run(state, func(t *testing.T) {
			r, dst, src := setupResolver(t)
			kind := config.IntegrationCost
			apply(t, r, src, Update{Action: "save", Kind: kind, URL: stringPtr("https://cost.example")})
			file, _, err := r.Store.Read()
			if err != nil {
				t.Fatal(err)
			}
			original := dst.Fingerprint
			if state == "changed" {
				original = "previous"
			}
			if state == "unknown" {
				original = ""
			}
			settings := config.IntegrationSettings{Target: original, ClusterID: "existing-id", Kubecost: &opencost.Connection{APIKey: "fixture"}}
			if state == "invalid filter" {
				settings.ClusterID = "bad\nid"
			}
			file.Profiles[dst.Binding] = config.ClusterProfile{Context: dst.Context, Integrations: map[config.Integration]config.IntegrationSettings{kind: settings}}
			raw, err := json.Marshal(file)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(r.Store.Path, raw, 0600); err != nil {
				t.Fatal(err)
			}
			view := r.Resolve(dst, kind, true).View
			if view.State != "error" || !view.SecretSet || strings.Contains(view.Error, "Helm") {
				t.Fatal("expected local repair guidance")
			}
			if view.ClusterID != settings.ClusterID {
				t.Fatal("saved mapping missing from profile")
			}
			draft := view.ClusterID
			if view.ClusterIDNeedsReview {
				draft = ""
			}
			if (state == "same") != (draft != "") {
				t.Fatal("incorrect filter offered in copy draft")
			}
			got := apply(t, r, dst, Update{Action: "copy", Kind: kind, Binding: src.Binding, URL: stringPtr("https://cost.example"), Mode: stringPtr("kubecost"), ClusterID: &draft, ConfirmRemoval: true, Secret: &SecretEdit{Action: "keep"}})
			if got.Err != nil || got.View.SecretSet {
				t.Fatal("unexpected saved profile")
			}
			if (state == "same") != (got.Settings.ClusterID != "") {
				t.Error("copy did not distinguish the destination cluster")
			}
		})
	}
}
func TestUnboundLegacyCredentialOffersRepairWithoutImport(t *testing.T) {
	r, target, _ := setupResolver(t)
	if _, err := config.Update(func(c *config.Config) { c.KubecostAPIKey = "fixture"; c.ArgoCDToken = "fixture" }); err != nil {
		t.Fatal(err)
	}
	for _, kind := range []config.Integration{config.IntegrationCost, config.IntegrationArgoCD} {
		view := r.Resolve(target, kind, true).View
		if view.State != "auto" || view.SecretSet || view.Legacy == nil || view.Legacy.SecretSet || view.Legacy.Error == "" {
			t.Fatalf("%s: expected blocked, redacted legacy offer", kind)
		}
	}
}
