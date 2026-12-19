package helm

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/release"
)

func TestInspectCloudReleaseWithClassifiesEnrollmentStates(t *testing.T) {
	tests := []struct {
		name   string
		status release.Status
		want   CloudReleaseState
	}{
		{name: "deployed", status: release.StatusDeployed, want: CloudReleaseDeployed},
		{name: "pending", status: release.StatusPendingUpgrade, want: CloudReleasePending},
		{name: "failed history", status: release.StatusFailed, want: CloudReleaseHistory},
		{name: "uninstalled history", status: release.StatusUninstalled, want: CloudReleaseHistory},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := memoryActionConfig(t)
			seedRelease(t, cfg, "radar", tc.status, 4)
			got, err := inspectCloudReleaseWith(cfg, "radar")
			if err != nil {
				t.Fatal(err)
			}
			if got.State != tc.want || got.Status != tc.status.String() || got.Revision != 4 {
				t.Fatalf("inspection = %+v, want state %s/status %s/revision 4", got, tc.want, tc.status)
			}
		})
	}

	got, err := inspectCloudReleaseWith(memoryActionConfig(t), "radar")
	if err != nil {
		t.Fatal(err)
	}
	if got.State != CloudReleaseNone || got.Revision != 0 {
		t.Fatalf("missing inspection = %+v, want none", got)
	}
}

func TestCloudUpgradeValuesClearsOnlyImageTag(t *testing.T) {
	input := map[string]any{
		"image": map[string]any{"repository": "mirror.example/radar", "tag": "old-pin"},
		"rbac":  map[string]any{"selfUpgrade": false},
	}
	got := cloudUpgradeValues(input)
	image := got["image"].(map[string]any)
	if image["tag"] != "" || image["repository"] != "mirror.example/radar" {
		t.Fatalf("image override = %#v", image)
	}
	if got["rbac"].(map[string]any)["selfUpgrade"] != false {
		t.Fatalf("unrelated values changed: %#v", got)
	}
	if input["image"].(map[string]any)["tag"] != "old-pin" {
		t.Fatal("cloudUpgradeValues mutated its input")
	}
}

func TestRejectChartDowngrade(t *testing.T) {
	if err := RejectChartDowngrade("1.6.0", "1.6.0"); err != nil {
		t.Fatalf("same version rejected: %v", err)
	}
	if err := RejectChartDowngrade("1.6.0", "1.7.0"); err != nil {
		t.Fatalf("upgrade rejected: %v", err)
	}
	err := RejectChartDowngrade("1.7.0", "1.6.0")
	if _, ok := err.(*ChartDowngradeError); !ok {
		t.Fatalf("downgrade error = %T: %v", err, err)
	}
}

func TestPreCloudDeploymentRefDoesNotRequireCloudMode(t *testing.T) {
	manifest := `apiVersion: apps/v1
kind: Deployment
metadata:
  name: custom-radar
  namespace: observability
  labels:
    helm.sh/chart: radar-1.4.0
    app.kubernetes.io/instance: custom
spec:
  selector:
    matchLabels: {app.kubernetes.io/name: radar, app.kubernetes.io/instance: custom}
  template:
    spec:
      containers:
      - name: radar
        image: ghcr.io/skyhook-io/radar:1.4.2
`
	ref, err := preCloudDeploymentRef(manifest, "fallback", "custom")
	if err != nil {
		t.Fatal(err)
	}
	if ref.Name != "custom-radar" || ref.Namespace != "observability" {
		t.Fatalf("deployment = %+v", ref)
	}
	if _, err := cloudDeploymentRef(manifest, "fallback"); err == nil {
		t.Fatal("pre-Cloud deployment unexpectedly matched Cloud finder")
	}
}

func TestSummarizeCloudUpgradeValuesUsesEffectiveChartDefaults(t *testing.T) {
	loaded, err := loader.Load("../../deploy/helm/radar")
	if err != nil {
		t.Fatal(err)
	}
	rel := &release.Release{
		Chart: loaded,
		Config: map[string]any{
			"auth":  map[string]any{"mode": "oidc"},
			"image": map[string]any{"tag": "1.6.1-custom"},
			"rbac":  map[string]any{"selfUpgrade": true},
		},
	}
	summary, err := summarizeCloudUpgradeValues(rel)
	if err != nil {
		t.Fatal(err)
	}
	if summary.AuthMode != "oidc" || summary.ImageTag != "1.6.1-custom" || summary.EffectiveImageTag != "1.6.1-custom" {
		t.Fatalf("summary = %+v", summary)
	}
	if !summary.RBAC["selfUpgrade"] || !summary.RBAC["podLogs"] || summary.RBAC["helm"] {
		t.Fatalf("effective RBAC = %#v", summary.RBAC)
	}

	summary.RBAC["podLogs"] = false
	second, err := summarizeCloudUpgradeValues(rel)
	if err != nil || !second.RBAC["podLogs"] {
		t.Fatal("summary mutation leaked into release values")
	}
}

func TestValidateOfficialRadarChart(t *testing.T) {
	official := &chart.Chart{Metadata: &chart.Metadata{
		Name: "radar", Version: "1.7.0", Sources: []string{"https://github.com/skyhook-io/radar"},
	}}
	if err := validateOfficialRadarChart("radar", "radar", official); err != nil {
		t.Fatal(err)
	}
	lookalike := &chart.Chart{Metadata: &chart.Metadata{
		Name: "radar", Version: "1.7.0", Sources: []string{"https://example.com/lookalike"},
	}}
	err := validateOfficialRadarChart("radar", "radar", lookalike)
	if _, ok := err.(*NotOfficialRadarReleaseError); !ok {
		t.Fatalf("lookalike error = %T: %v", err, err)
	}
}

func TestDeployedCloudDisabledRequiresSafeRollbackState(t *testing.T) {
	loaded, err := loader.Load("../../deploy/helm/radar")
	if err != nil {
		t.Fatal(err)
	}
	rel := &release.Release{
		Chart: loaded, Config: map[string]any{},
		Info: &release.Info{Status: release.StatusDeployed},
	}
	safe, err := deployedCloudDisabled(rel)
	if err != nil || !safe {
		t.Fatalf("standalone deployed release safe = %v, %v", safe, err)
	}
	rel.Config = map[string]any{"cloud": map[string]any{"enabled": true, "existingSecret": "radar-cloud-config"}}
	safe, err = deployedCloudDisabled(rel)
	if err != nil || safe {
		t.Fatalf("Cloud deployed release safe = %v, %v", safe, err)
	}
	rel.Info.Status = release.StatusFailed
	rel.Config = map[string]any{}
	safe, err = deployedCloudDisabled(rel)
	if err != nil || safe {
		t.Fatalf("failed release safe = %v, %v", safe, err)
	}
}

func TestPreparedReleaseIdentityRollbackMatchIgnoresOnlyRevision(t *testing.T) {
	original := preparedReleaseIdentity{
		revision:     4,
		namespace:    "radar",
		status:       release.StatusDeployed,
		chartName:    "radar",
		chartVersion: "1.5.4",
		appVersion:   "1.6.1",
		manifestHash: sha256.Sum256([]byte("manifest")),
		configHash:   sha256.Sum256([]byte("config")),
	}
	rolledBack := original
	rolledBack.revision = 6
	if !original.sameReleaseContent(rolledBack) {
		t.Fatal("exact rollback content at a later Helm revision was rejected")
	}
	changed := rolledBack
	changed.configHash = sha256.Sum256([]byte("changed"))
	if original.sameReleaseContent(changed) {
		t.Fatal("different rollback values were accepted")
	}
	changed = rolledBack
	changed.status = release.StatusFailed
	if original.sameReleaseContent(changed) {
		t.Fatal("non-deployed rollback was accepted")
	}
	changed = rolledBack
	changed.namespace = "other"
	if original.sameReleaseContent(changed) {
		t.Fatal("rollback recorded in another namespace was accepted")
	}

	rel := &release.Release{Name: "radar", Namespace: "radar", Version: 4, Info: &release.Info{Status: release.StatusDeployed}, Manifest: "manifest"}
	moved := *rel
	moved.Namespace = "other"
	before, err := releaseIdentity(rel)
	if err != nil {
		t.Fatal(err)
	}
	after, err := releaseIdentity(&moved)
	if err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Fatal("a release record moved to another namespace kept its prepared identity")
	}
}

func TestValidatePreparedCloudMutationSurfaceRejectsUnpreflightedObjects(t *testing.T) {
	if err := validatePreparedCloudMutationSurface(&release.Release{Hooks: []*release.Hook{{Name: "migrate"}}}); err == nil || !strings.Contains(err.Error(), "hook") {
		t.Fatalf("hook validation error = %v", err)
	}
	if err := validatePreparedCloudMutationSurface(&release.Release{Manifest: "# HIDDEN: The Secret output has been suppressed\n"}); err == nil || !strings.Contains(err.Error(), "Secret") {
		t.Fatalf("hidden Secret validation error = %v", err)
	}
	withCRD := &chart.Chart{Files: []*chart.File{{Name: "crds/example.yaml", Data: []byte("apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\n")}}}
	if err := validatePreparedCloudMutationSurface(&release.Release{Chart: withCRD}); err == nil || !strings.Contains(err.Error(), "CRD") {
		t.Fatalf("CRD validation error = %v", err)
	}
	if err := validatePreparedCloudMutationSurface(&release.Release{Manifest: "apiVersion: v1\nkind: Service\n"}); err != nil {
		t.Fatalf("ordinary manifest rejected: %v", err)
	}
}

func TestPrepareCloudUpgradeRefusesReleaseRunningOutsideItsStorageNamespace(t *testing.T) {
	cfg := memoryActionConfig(t)
	currentChart, err := loader.Load("../../deploy/helm/radar")
	if err != nil {
		t.Fatal(err)
	}
	currentChart.Metadata.Version = "1.6.0"
	currentChart.Metadata.AppVersion = "1.6.2"
	currentReq := &InstallRequest{ReleaseName: "radar", Namespace: "radar-system", ChartName: "radar", Version: "1.6.0", Repository: "unused"}
	current, err := runServerDryRun(context.Background(), cfg, currentReq, currentChart)
	if err != nil {
		t.Fatalf("render current release: %v", err)
	}
	current.Info.Status = release.StatusDeployed
	current.Version = 3
	if err := cfg.Releases.Create(current); err != nil {
		t.Fatal(err)
	}

	request := InstallRequest{ReleaseName: "radar", Namespace: "flux-system", ChartName: "radar", Repository: "unused"}
	_, err = (&Client{}).prepareCloudUpgradeWith(context.Background(), cfg, request, "1.5.4")
	if err == nil || !strings.Contains(err.Error(), `history in namespace "flux-system" but runs in "radar-system"`) {
		t.Fatalf("split-namespace release was not refused: %v", err)
	}

	// A record without a namespace says nothing about where the release runs.
	unrecorded := memoryActionConfig(t)
	blank := *current
	blank.Namespace = ""
	if err := unrecorded.Releases.Create(&blank); err != nil {
		t.Fatal(err)
	}
	targetChart, err := loader.Load("../../deploy/helm/radar")
	if err != nil {
		t.Fatal(err)
	}
	targetChart.Metadata.Version = "1.7.0"
	targetChart.Metadata.AppVersion = "1.7.2"
	server := preparedChartServer(t, targetChart)
	defer server.Close()
	request.Repository = server.URL
	_, err = (&Client{}).prepareCloudUpgradeWith(context.Background(), unrecorded, request, "1.5.4")
	if err != nil && strings.Contains(err.Error(), "keeps its Helm history") {
		t.Fatalf("release without a recorded namespace was refused as split: %v", err)
	}
}

func TestPrepareCloudUpgradePinsReleaseAndUpgradesToChartAppVersion(t *testing.T) {
	cfg := memoryActionConfig(t)
	currentChart, err := loader.Load("../../deploy/helm/radar")
	if err != nil {
		t.Fatal(err)
	}
	currentChart.Metadata.Version = "1.6.0"
	currentChart.Metadata.AppVersion = "1.6.2"
	currentReq := &InstallRequest{
		ReleaseName: "radar", Namespace: "default", ChartName: "radar",
		Version: "1.6.0", Repository: "unused",
		Values: map[string]any{"image": map[string]any{"tag": "1.5.9-pinned"}},
	}
	current, err := runServerDryRun(context.Background(), cfg, currentReq, currentChart)
	if err != nil {
		t.Fatalf("render current release: %v", err)
	}
	current.Info.Status = release.StatusDeployed
	current.Version = 6
	current.Config = currentReq.Values
	if err := cfg.Releases.Create(current); err != nil {
		t.Fatal(err)
	}

	targetChart, err := loader.Load("../../deploy/helm/radar")
	if err != nil {
		t.Fatal(err)
	}
	// The on-disk chart carries a 0.0.0-dev placeholder, which the stable-version
	// eligibility check rightly rejects — pin a stable version like a real release.
	targetChart.Metadata.Version = "1.7.0"
	targetChart.Metadata.AppVersion = "1.7.2"
	server := preparedChartServer(t, targetChart)
	defer server.Close()
	request := InstallRequest{
		ReleaseName: "radar", Namespace: "default", ChartName: "radar", Repository: server.URL,
		Values: map[string]any{
			"cloud": map[string]any{
				"enabled": true, "url": "wss://cloud.invalid/agent",
				"clusterName": "cluster-id", "existingSecret": "radar-cloud-config",
			},
			"auth": map[string]any{"mode": "proxy"},
		},
	}
	prepared, err := (&Client{}).prepareCloudUpgradeWith(context.Background(), cfg, request, "1.5.4")
	if err != nil {
		t.Fatal(err)
	}
	if prepared.CurrentRevision() != 6 || prepared.CurrentChartVersion() != "1.6.0" {
		t.Fatalf("current identity = revision %d/chart %s", prepared.CurrentRevision(), prepared.CurrentChartVersion())
	}
	if prepared.ChartVersion() != targetChart.Metadata.Version || prepared.AppVersion() != targetChart.Metadata.AppVersion {
		t.Fatalf("target = chart %s/app %s", prepared.ChartVersion(), prepared.AppVersion())
	}
	if prepared.CurrentValues().ImageTag != "1.5.9-pinned" {
		t.Fatalf("current values = %+v", prepared.CurrentValues())
	}
	if !strings.Contains(prepared.TargetManifest(), "ghcr.io/skyhook-io/radar:"+targetChart.Metadata.AppVersion) {
		t.Fatalf("target manifest did not clear image pin:\n%s", prepared.TargetManifest())
	}
	if strings.Contains(prepared.TargetManifest(), "1.5.9-pinned") {
		t.Fatal("target manifest retained the old image.tag pin")
	}
	if prepared.CurrentDeployment().Name != "radar" || prepared.Deployment().Name != "radar" {
		t.Fatalf("workloads = current %+v, target %+v", prepared.CurrentDeployment(), prepared.Deployment())
	}

	configChanged := *current
	configChanged.Config = map[string]any{"image": map[string]any{"tag": "out-of-band-edit"}}
	if err := cfg.Releases.Update(&configChanged); err != nil {
		t.Fatal(err)
	}
	_, err = prepared.recheck(cfg)
	if _, ok := err.(*ReleaseChangedError); !ok {
		t.Fatalf("same-revision values race error = %T: %v", err, err)
	}
	if err := cfg.Releases.Update(current); err != nil {
		t.Fatal(err)
	}

	changed := *current
	changed.Version = 7
	changed.Info = &release.Info{Status: release.StatusDeployed}
	if err := cfg.Releases.Create(&changed); err != nil {
		t.Fatal(err)
	}
	_, err = prepared.recheck(cfg)
	if _, ok := err.(*ReleaseChangedError); !ok {
		t.Fatalf("revision race error = %T: %v", err, err)
	}
}

// The chart refuses rbac.selfUpgrade=true on a release that sets
// disableSelfUpgrade: true, rbac.secretAccess: none or constrained
// impersonation. The release values a caller reads first say so, and adopting
// with selfUpgrade off passes the dry run that selfUpgrade on fails.
func TestCloudUpgradeSelfUpgradeAgainstReleaseSettings(t *testing.T) {
	constrained := map[string]any{
		"auth": map[string]any{"mode": "proxy", "impersonation": map[string]any{"mode": "constrained"}},
		"rbac": map[string]any{"podExec": false, "portForward": false, "selfUpgrade": false, "viewNodeRuntime": false},
	}
	for name, releaseValues := range map[string]map[string]any{
		"disableSelfUpgrade": {"disableSelfUpgrade": true},
		"secretAccess none":  {"rbac": map[string]any{"secretAccess": "none", "traffic": false}},
		"constrained":        constrained,
	} {
		t.Run(name, func(t *testing.T) {
			cfg := memoryActionConfig(t)
			currentChart, err := loader.Load("../../deploy/helm/radar")
			if err != nil {
				t.Fatal(err)
			}
			currentChart.Metadata.Version = "1.23.0"
			currentChart.Metadata.AppVersion = "1.23.0"
			current, err := runServerDryRun(context.Background(), cfg, &InstallRequest{
				ReleaseName: "radar", Namespace: "default", ChartName: "radar", Version: "1.23.0", Repository: "unused",
				Values: releaseValues,
			}, currentChart)
			if err != nil {
				t.Fatalf("render current release: %v", err)
			}
			current.Info.Status = release.StatusDeployed
			current.Config = releaseValues
			if err := cfg.Releases.Create(current); err != nil {
				t.Fatal(err)
			}

			summary, err := cloudReleaseValuesWith(cfg, "default", "radar")
			if err != nil {
				t.Fatal(err)
			}
			if name == "disableSelfUpgrade" && (!summary.DisableSelfUpgrade || summary.SecretAccess != "auto") {
				t.Fatalf("summary = %+v, want disableSelfUpgrade and secretAccess auto", summary)
			}
			if name == "secretAccess none" && (summary.DisableSelfUpgrade || summary.SecretAccess != "none") {
				t.Fatalf("summary = %+v, want secretAccess none", summary)
			}
			if name == "constrained" && summary.ImpersonationMode != "constrained" {
				t.Fatalf("summary = %+v, want constrained impersonation", summary)
			}

			targetChart, err := loader.Load("../../deploy/helm/radar")
			if err != nil {
				t.Fatal(err)
			}
			targetChart.Metadata.Version = "1.24.0"
			targetChart.Metadata.AppVersion = "1.24.0"
			server := preparedChartServer(t, targetChart)
			defer server.Close()
			prepare := func(selfUpgrade bool) error {
				_, err := (&Client{}).prepareCloudUpgradeWith(context.Background(), cfg, InstallRequest{
					ReleaseName: "radar", Namespace: "default", ChartName: "radar", Repository: server.URL,
					Values: map[string]any{
						"cloud": map[string]any{
							"enabled": true, "url": "wss://cloud.invalid/agent",
							"clusterName": "cluster-id", "existingSecret": "radar-cloud-config",
						},
						"rbac": map[string]any{"selfUpgrade": selfUpgrade},
					},
				}, "1.5.4")
				return err
			}
			conflict := "rbac.selfUpgrade=true conflicts"
			if name == "constrained" {
				conflict = "cannot be used with rbac.selfUpgrade=true"
			}
			if err := prepare(true); err == nil || !strings.Contains(err.Error(), conflict) {
				t.Fatalf("selfUpgrade on: err = %v, want the chart's conflict", err)
			}
			if err := prepare(false); err != nil {
				t.Fatalf("selfUpgrade off: %v", err)
			}
		})
	}
}

// An OSS release with rbac.create=false has no chart RBAC for Radar Cloud's
// role bindings to join, so the chart refuses the adoption with its own reason
// until the release also sets cloud.defaultRbac.create=false.
func TestCloudUpgradeOfAReleaseWithoutChartRBAC(t *testing.T) {
	for name, tc := range map[string]struct {
		releaseValues map[string]any
		refused       bool
	}{
		"Radar Cloud bindings asked for": {releaseValues: map[string]any{"rbac": map[string]any{"create": false}}, refused: true},
		"bindings turned off": {releaseValues: map[string]any{
			"rbac":  map[string]any{"create": false},
			"cloud": map[string]any{"defaultRbac": map[string]any{"create": false}},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := memoryActionConfig(t)
			currentChart, err := loader.Load("../../deploy/helm/radar")
			if err != nil {
				t.Fatal(err)
			}
			currentChart.Metadata.Version = "1.23.0"
			currentChart.Metadata.AppVersion = "1.23.0"
			current, err := runServerDryRun(context.Background(), cfg, &InstallRequest{
				ReleaseName: "radar", Namespace: "default", ChartName: "radar", Version: "1.23.0", Repository: "unused",
				Values: tc.releaseValues,
			}, currentChart)
			if err != nil {
				t.Fatalf("render current release: %v", err)
			}
			current.Info.Status = release.StatusDeployed
			current.Config = tc.releaseValues
			if err := cfg.Releases.Create(current); err != nil {
				t.Fatal(err)
			}
			summary, err := cloudReleaseValuesWith(cfg, "default", "radar")
			if err != nil {
				t.Fatal(err)
			}
			if create, ok := summary.RBAC["create"]; !ok || create {
				t.Fatalf("summary.RBAC = %v, want create false", summary.RBAC)
			}

			targetChart, err := loader.Load("../../deploy/helm/radar")
			if err != nil {
				t.Fatal(err)
			}
			targetChart.Metadata.Version = "1.24.0"
			targetChart.Metadata.AppVersion = "1.24.0"
			server := preparedChartServer(t, targetChart)
			defer server.Close()
			_, err = (&Client{}).prepareCloudUpgradeWith(context.Background(), cfg, InstallRequest{
				ReleaseName: "radar", Namespace: "default", ChartName: "radar", Repository: server.URL,
				Values: map[string]any{
					"cloud": map[string]any{
						"enabled": true, "url": "wss://cloud.invalid/agent",
						"clusterName": "cluster-id", "existingSecret": "radar-cloud-config",
					},
					"rbac": map[string]any{"selfUpgrade": false},
				},
			}, "1.5.4")
			if !tc.refused {
				if err != nil {
					t.Fatalf("adopt: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "templates/validate.yaml") ||
				!strings.Contains(err.Error(), "rbac.create=false renders no RBAC, but cloud.defaultRbac.create=true asks for the Radar Cloud role bindings") {
				t.Fatalf("adopt: err = %v, want the chart's own refusal", err)
			}
		})
	}
}

func TestResolvePreparedChartSummaryUsesVerifiedArchive(t *testing.T) {
	loaded, err := loader.Load("../../deploy/helm/radar")
	if err != nil {
		t.Fatal(err)
	}
	loaded.Metadata.Version = "1.7.0"
	loaded.Metadata.AppVersion = "1.7.2"
	server := preparedChartServer(t, loaded)
	defer server.Close()
	client := &Client{}
	summary, err := client.ResolvePreparedChartSummary(context.Background(), &InstallRequest{
		ReleaseName: "radar", Namespace: "radar", ChartName: "radar", Repository: server.URL,
	}, "1.5.4")
	if err != nil {
		t.Fatal(err)
	}
	if summary.ChartVersion != loaded.Metadata.Version || summary.AppVersion != loaded.Metadata.AppVersion {
		t.Fatalf("summary = %+v", summary)
	}
}

func preparedChartServer(t *testing.T, loaded *chart.Chart) *httptest.Server {
	t.Helper()
	archivePath, err := chartutil.Save(loaded, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(archivePath)
	if err != nil {
		t.Fatal(err)
	}
	digest := sha256.Sum256(archive)
	index := fmt.Sprintf(`apiVersion: v1
entries:
  radar:
  - apiVersion: v2
    name: radar
    version: %s
    appVersion: %q
    sources: [https://github.com/skyhook-io/radar]
    urls: [radar-%s.tgz]
    digest: %s
`, loaded.Metadata.Version, loaded.Metadata.AppVersion, loaded.Metadata.Version, hex.EncodeToString(digest[:]))
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.yaml":
			_, _ = w.Write([]byte(index))
		case "/radar-" + loaded.Metadata.Version + ".tgz":
			_, _ = w.Write(archive)
		default:
			http.NotFound(w, r)
		}
	}))
}

// A caller that reads release values before PrepareCloudUpgrade gets the same
// refusal it would: a missing or failed release isn't deployed, and a release
// of another chart isn't Radar's.
func TestCloudReleaseValuesRefusesLikePrepareCloudUpgrade(t *testing.T) {
	cfg := memoryActionConfig(t)
	if _, err := cloudReleaseValuesWith(cfg, "default", "radar"); err == nil {
		t.Fatal("missing release: want an error")
	} else if _, ok := err.(*CloudReleaseNotDeployedError); !ok {
		t.Fatalf("missing release error = %T: %v", err, err)
	}

	radarChart, err := loader.Load("../../deploy/helm/radar")
	if err != nil {
		t.Fatal(err)
	}
	failed := &release.Release{Name: "radar", Namespace: "default", Version: 1, Chart: radarChart,
		Info: &release.Info{Status: release.StatusFailed}, Config: map[string]any{"auth": map[string]any{"mode": "oidc"}}}
	if err := cfg.Releases.Create(failed); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudReleaseValuesWith(cfg, "default", "radar"); err == nil {
		t.Fatal("failed release: want an error")
	} else if _, ok := err.(*CloudReleaseNotDeployedError); !ok {
		t.Fatalf("failed release error = %T: %v", err, err)
	}

	other := *radarChart
	otherMeta := *radarChart.Metadata
	otherMeta.Name = "not-radar"
	other.Metadata = &otherMeta
	cfg = memoryActionConfig(t)
	if err := cfg.Releases.Create(&release.Release{Name: "radar", Namespace: "default", Version: 1, Chart: &other,
		Info: &release.Info{Status: release.StatusDeployed}}); err != nil {
		t.Fatal(err)
	}
	if _, err := cloudReleaseValuesWith(cfg, "default", "radar"); err == nil {
		t.Fatal("another chart's release: want an error")
	} else if _, ok := err.(*NotOfficialRadarReleaseError); !ok {
		t.Fatalf("another chart's release error = %T: %v", err, err)
	}
}

func TestExtraArgsTurnOn(t *testing.T) {
	for _, tc := range []struct {
		args []any
		want bool
	}{
		{args: []any{"--disable-self-upgrade"}, want: true},
		{args: []any{"-disable-self-upgrade=true"}, want: true},
		{args: []any{"--list-page-size=200", "--disable-self-upgrade=1"}, want: true},
		{args: []any{"--disable-self-upgrade=false"}, want: false},
		{args: []any{"--disable-self-upgrade-later"}, want: false},
		{args: []any{"disable-self-upgrade"}, want: false},
		{args: nil, want: false},
		{args: []any{"--disable-self-upgrade", "--disable-self-upgrade=false"}, want: false},
		{args: []any{"--disable-self-upgrade=false", "--disable-self-upgrade"}, want: true},
		{args: []any{"--", "--disable-self-upgrade"}, want: false},
		{args: []any{"--disable-self-upgrade={{ true }}"}, want: true},
		{args: []any{"--disable-self-upgrade=$(OPT_OUT)"}, want: true},
		{args: []any{`{{ "--disable-self-upgrade" }}`}, want: true},
	} {
		got := extraArgsTurnOn(map[string]any{"extraArgs": tc.args}, "disable-self-upgrade")
		if got != tc.want {
			t.Errorf("extraArgsTurnOn(%v) = %v, want %v", tc.args, got, tc.want)
		}
	}
}
