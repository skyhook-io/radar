package config

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/skyhook-io/radar/pkg/argoapi"
	"github.com/skyhook-io/radar/pkg/opencost"
	"github.com/skyhook-io/radar/pkg/prom"
)

func connectionFixture() ClusterProfiles {
	p := ClusterProfiles{Version: 1, Profiles: map[string]ClusterProfile{}}
	for _, binding := range []string{"a", "b"} {
		p.Profiles[binding] = ClusterProfile{Context: binding, Source: "/kubeconfig", InFileName: binding, Integrations: map[Integration]IntegrationSettings{
			IntegrationMetrics: {Target: binding, Prometheus: &prom.Connection{URL: "https://metrics", Headers: map[string]string{"Authorization": "saved-secret"}}},
		}}
	}
	return p
}

func writeConnectionFixture(t *testing.T, p ClusterProfiles) (*ProfileStore, string) {
	t.Helper()
	s := &ProfileStore{Path: filepath.Join(t.TempDir(), "clusters.json")}
	data, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Path, data, 0600); err != nil {
		t.Fatal(err)
	}
	_, rev, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	return s, rev
}

func TestIntegrationSettingsRejectContradictions(t *testing.T) {
	cases := []struct {
		kind Integration
		a    IntegrationSettings
	}{
		{IntegrationMetrics, IntegrationSettings{Mode: "auto", Prometheus: &prom.Connection{URL: "https://metrics"}, Target: "a"}},
		{IntegrationMetrics, IntegrationSettings{Mode: "connection", Target: "a"}},
		{IntegrationMetrics, IntegrationSettings{Prometheus: &prom.Connection{URL: "https://metrics"}}},
		{IntegrationArgoCD, IntegrationSettings{Prometheus: &prom.Connection{URL: "https://metrics"}, Target: "a"}},
		{IntegrationArgoCD, IntegrationSettings{Mode: "auto", ArgoCD: &argoapi.Connection{URL: "https://argo"}}},
		{IntegrationArgoCD, IntegrationSettings{Target: "a", ArgoCD: &argoapi.Connection{Token: "synthetic"}}},
		{IntegrationCost, IntegrationSettings{Mode: "prometheus", ClusterID: "other", Target: "a"}},
		{IntegrationCost, IntegrationSettings{Target: "a", Kubecost: &opencost.Connection{APIKey: "synthetic"}}},
	}
	for _, tc := range cases {
		if tc.a.Validate(tc.kind) == nil {
			t.Errorf("accepted invalid %s assignment: %+v", tc.kind, tc.a)
		}
	}
}

func TestLokiSettingsValidate(t *testing.T) {
	loki := &prom.Connection{URL: "http://loki.example:3100"}
	if err := (IntegrationSettings{Loki: loki, Target: "a"}).Validate(IntegrationLoki); err != nil {
		t.Fatalf("Loki-only settings rejected: %v", err)
	}
	for _, tc := range []struct {
		kind Integration
		a    IntegrationSettings
	}{
		{IntegrationLoki, IntegrationSettings{Loki: loki, Kubecost: &opencost.Connection{URL: "https://cost"}, Target: "a"}},
		{IntegrationLoki, IntegrationSettings{Loki: loki, Prometheus: &prom.Connection{URL: "https://metrics"}, Target: "a"}},
		{IntegrationLoki, IntegrationSettings{Loki: loki, Mode: "auto", Target: "a"}},
		{IntegrationLoki, IntegrationSettings{Loki: loki}},
		{IntegrationMetrics, IntegrationSettings{Loki: loki, Target: "a"}},
		{IntegrationArgoCD, IntegrationSettings{Loki: loki, Target: "a"}},
		{IntegrationCost, IntegrationSettings{Loki: loki, Target: "a"}},
	} {
		if tc.a.Validate(tc.kind) == nil {
			t.Errorf("accepted invalid %s assignment: %+v", tc.kind, tc.a)
		}
	}
	if err := (IntegrationSettings{}).Validate("nope"); err == nil || err.Error() != "unknown integration type" {
		t.Errorf("unknown kind: %v", err)
	}
	if c := (IntegrationSettings{Loki: &prom.Connection{URL: "u", Headers: map[string]string{"k": "v"}}}).Clone(); true {
		c.Loki.Headers["k"] = "changed"
		if c.URL() != "u" {
			t.Errorf("URL() ignores Loki")
		}
	}
}

func TestConnectionStorePreservesUnrelatedInvalidRecords(t *testing.T) {
	p := connectionFixture()
	p.Profiles["a"].Integrations[IntegrationArgoCD] = IntegrationSettings{Target: "a", ArgoCD: &argoapi.Connection{URL: "not-a-url"}}
	s, rev := writeConnectionFixture(t, p)
	_, err := s.Update(context.Background(), rev, func(file *ClusterProfiles) error {
		c := file.Profiles["a"].Integrations[IntegrationMetrics]
		c.Prometheus.Headers["Authorization"] = "rotated"
		file.Profiles["a"].Integrations[IntegrationMetrics] = c
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	got, rev, err := s.Read()
	if err != nil || got.Profiles["a"].Integrations[IntegrationArgoCD].ArgoCD.URL != "not-a-url" {
		t.Fatal("invalid unrelated record was lost", err)
	}
	_, err = s.Update(context.Background(), rev, func(file *ClusterProfiles) error {
		c := file.Profiles["a"].Integrations[IntegrationMetrics]
		c.Prometheus.URL = "https://user:password@metrics"
		file.Profiles["a"].Integrations[IntegrationMetrics] = c
		return nil
	})
	if !errors.Is(err, ErrProfileInvalid) {
		t.Fatalf("invalid touched record: %v", err)
	}
}

func TestRemovalOnlyDeletesSelectedSettings(t *testing.T) {
	s, rev := writeConnectionFixture(t, connectionFixture())
	_, err := s.Update(context.Background(), rev, func(file *ClusterProfiles) error {
		return file.RemoveSettings("a", IntegrationMetrics)
	})
	if err != nil {
		t.Fatal(err)
	}
	got, _, err := s.Read()
	if err != nil || len(got.Profiles) != 1 || got.Profiles["b"].Integrations[IntegrationMetrics].Prometheus.Headers["Authorization"] != "saved-secret" {
		t.Fatal("removal affected another cluster", err)
	}
}

func TestUnchangedInvalidSettingsWithEmptyHeadersDoNotBlockSave(t *testing.T) {
	for _, headers := range []string{"headers", "headersFromEnv"} {
		t.Run(headers, func(t *testing.T) {
			s := &ProfileStore{Path: filepath.Join(t.TempDir(), "clusters.json")}
			raw := `{"version":1,"profiles":{"a":{"context":"a","integrations":{}},"b":{"context":"b","integrations":{"metrics":{"target":"b","prometheus":{"url":"ftp://metrics.example","` + headers + `":{}}}}}}}`
			if err := os.WriteFile(s.Path, []byte(raw), 0600); err != nil {
				t.Fatal(err)
			}
			_, revision, err := s.Read()
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.Update(context.Background(), revision, func(file *ClusterProfiles) error {
				file.Profiles["a"].Integrations[IntegrationArgoCD] = IntegrationSettings{Target: "a", ArgoCD: &argoapi.Connection{URL: "https://argo.example"}}
				return nil
			})
			if err != nil {
				t.Fatal("unrelated save blocked by unchanged invalid settings", err)
			}
			got, revision, err := s.Read()
			if err != nil || got.Settings("b", IntegrationMetrics).Prometheus.URL != "ftp://metrics.example" {
				t.Fatal("invalid connection lost", err)
			}
			_, err = s.Update(context.Background(), revision, func(file *ClusterProfiles) error {
				file.Profiles["b"].Integrations[IntegrationMetrics].Prometheus.URL = "ftp://changed.example"
				return nil
			})
			if !errors.Is(err, ErrProfileInvalid) {
				t.Fatal("changed invalid settings accepted", err)
			}
		})
	}
}

func TestProfileReadSinceDetectsSameSizeSameTimestamp(t *testing.T) {
	s, rev := writeConnectionFixture(t, connectionFixture())
	info, err := os.Stat(s.Path)
	if err != nil {
		t.Fatal(err)
	}
	p, _, err := s.Read()
	if err != nil {
		t.Fatal(err)
	}
	c := p.Profiles["a"].Integrations[IntegrationMetrics]
	c.Prometheus.Headers["Authorization"] = "other-secret"
	p.Profiles["a"].Integrations[IntegrationMetrics] = c
	data, _ := json.Marshal(p)
	if err := os.WriteFile(s.Path, data, 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(s.Path, info.ModTime(), info.ModTime()); err != nil {
		t.Fatal(err)
	}
	got, next, changed, err := s.ReadSince(rev)
	if err != nil || !changed || next == rev || got.Profiles["a"].Integrations[IntegrationMetrics].Prometheus.Headers["Authorization"] != "other-secret" {
		t.Fatal("missed content change", err)
	}
	_, _, changed, err = s.ReadSince(next)
	if err != nil || changed {
		t.Fatal("unchanged file reparsed", err)
	}
}
