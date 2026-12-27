package k8s

import (
	"path/filepath"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart/loader"
	"k8s.io/apimachinery/pkg/util/version"
	"sigs.k8s.io/yaml"
)

// Radar Hub reads these lines from the published chart to tell owners what a
// full upgrade adds.
func TestChartChanges(t *testing.T) {
	chart, err := loader.Load(filepath.Join("..", "..", "deploy", "helm", "radar"))
	if err != nil {
		t.Fatal(err)
	}
	var changes []struct {
		Since string `json:"since"`
		Text  string `json:"text"`
	}
	if err := yaml.UnmarshalStrict([]byte(chart.Metadata.Annotations["radarhq.io/chart-changes"]), &changes); err != nil {
		t.Fatal(err)
	}
	previous := version.MustParseSemantic("0.0.0")
	var all strings.Builder
	for _, change := range changes {
		since, err := version.ParseSemantic(change.Since)
		if err != nil {
			t.Errorf("%q: %v", change.Text, err)
			continue
		}
		if since.LessThan(previous) {
			t.Errorf("%q: %s is listed after %s", change.Text, since, previous)
		}
		previous = since
		if change.Text == "" || len(change.Text) > 100 {
			t.Errorf("line for %s must be 1 to 100 characters: %q", since, change.Text)
		}
		all.WriteString(change.Text + "\n")
	}

	names := map[string]string{"argocd": "Argo CD", "cnpg": "CloudNativePG", "keda": "KEDA", "velero": "Velero"}
	for grant, capability := range integrationWriteBaseline(t).Capabilities {
		if capability.Default == nil || !*capability.Default {
			continue
		}
		if name := names[grant]; name == "" || !strings.Contains(all.String(), name) {
			t.Errorf("Owners get %q by default, but no radarhq.io/chart-changes line in Chart.yaml names it", grant)
		}
	}
}
