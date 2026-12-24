package k8score

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// Shapes copied from a live Sveltos v1.18.0 ClusterReport of a dry-run
// profile previewing a change to a ConfigMap and a Secret it already deployed.
const (
	configMapDiff = "--- deployed: ConfigMap team-quotas\n+++ proposed: ConfigMap team-quotas\n@@ -1,8 +1,8 @@\n apiVersion: v1\n data:\n-  cpu: \"40\"\n+  cpu: \"60\"\n"
	secretDiff    = "--- deployed: Secret quota-api-key\n+++ proposed: Secret quota-api-key\n@@ -1,6 +1,6 @@\n apiVersion: v1\n data:\n-  key: cm90YXRlZC1rZXktdmFsdWU=\n+  key: c2Vjb25kLXJvdGF0aW9uLXZhbHVl\n"
	valuesDiff    = "--- deployed values\n+++ proposed values\n@@ -1,2 +1,2 @@\n-password: old\n+password: new\n"
	conflict      = "A conflict was detected while deploying resource Secret:platform-guardrails/token."
)

func sveltosReport(apiVersion string) *unstructured.Unstructured {
	entry := func(kind, group, action, message string) any {
		return map[string]any{
			"action":   action,
			"message":  message,
			"resource": map[string]any{"group": group, "version": "v1", "kind": kind, "namespace": "platform-baseline", "name": "x"},
		}
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion,
		"kind":       "ClusterReport",
		"metadata":   map[string]any{"name": "team-quotas--sveltos--spoke-a", "namespace": "fleet"},
		"status": map[string]any{
			"resourceReports": []any{
				entry("ConfigMap", "", "Update", configMapDiff),
				entry("Secret", "", "Update", secretDiff),
				entry("Secret", "", "Conflict", conflict),
			},
			"kustomizeResourceReports": []any{entry("Secret", "", "Update", secretDiff)},
			"helmResourceReports":      []any{entry("Secret", "", "Update", secretDiff)},
			"releaseReports": []any{
				map[string]any{"chartName": "podinfo", "releaseNamespace": "podinfo", "chartVersion": "6.17.0", "action": "Update Values", "message": valuesDiff},
				map[string]any{"chartName": "edge", "releaseNamespace": "edge", "chartVersion": "6.17.0", "action": "No Action", "message": "Already managing this helm release and specified version already installed"},
			},
		},
	}}
}

func reportMessages(t *testing.T, u *unstructured.Unstructured, list string) []string {
	t.Helper()
	entries, _, _ := unstructured.NestedSlice(u.Object, "status", list)
	var out []string
	for _, e := range entries {
		m, _ := e.(map[string]any)["message"].(string)
		out = append(out, m)
	}
	return out
}

func TestSveltosClusterReportRedactedOnEveryReadPath(t *testing.T) {
	paths := map[string]func(*unstructured.Unstructured) *unstructured.Unstructured{
		"informer transform": func(u *unstructured.Unstructured) *unstructured.Unstructured {
			out, err := DropUnstructuredManagedFields(u)
			if err != nil {
				t.Fatal(err)
			}
			return out.(*unstructured.Unstructured)
		},
		"direct read":               StripUnstructuredFields,
		"direct read, last-applied": StripUnstructuredFieldsPreserveLastApplied,
	}
	for name, read := range paths {
		t.Run(name, func(t *testing.T) {
			u := read(sveltosReport("config.projectsveltos.io/v1beta1"))
			got := reportMessages(t, u, "resourceReports")
			if got[0] != configMapDiff {
				t.Errorf("ConfigMap diff changed: %q", got[0])
			}
			if got[1] != SveltosSecretDiffWithheld {
				t.Errorf("Secret diff not withheld: %q", got[1])
			}
			if got[2] != conflict {
				t.Errorf("conflict message changed: %q", got[2])
			}
			for _, list := range []string{"kustomizeResourceReports", "helmResourceReports"} {
				if m := reportMessages(t, u, list)[0]; m != SveltosSecretDiffWithheld {
					t.Errorf("%s Secret diff not withheld: %q", list, m)
				}
			}
			releases := reportMessages(t, u, "releaseReports")
			if releases[0] != SveltosValuesDiffWithheld {
				t.Errorf("values diff not withheld: %q", releases[0])
			}
			if !strings.HasPrefix(releases[1], "Already managing") {
				t.Errorf("status message changed: %q", releases[1])
			}
		})
	}
}

func TestSveltosRedactionLeavesOtherClusterReportsAlone(t *testing.T) {
	u := StripUnstructuredFields(sveltosReport("openreports.io/v1alpha1"))
	if got := reportMessages(t, u, "resourceReports")[1]; got != secretDiff {
		t.Errorf("an openreports.io ClusterReport was rewritten: %q", got)
	}
}

func TestSveltosDirectReadDoesNotMutateInput(t *testing.T) {
	in := sveltosReport("config.projectsveltos.io/v1beta1")
	StripUnstructuredFields(in)
	if got := reportMessages(t, in, "resourceReports")[1]; got != secretDiff {
		t.Errorf("StripUnstructuredFields changed its input: %q", got)
	}
}

func TestSveltosProjectStructureAndRedactWith(t *testing.T) {
	in := sveltosReport("config.projectsveltos.io/v1beta1")
	entries, _, _ := unstructured.NestedSlice(in.Object, "status", "resourceReports")
	entries[2].(map[string]any)["message"] = "webhook rejected token=sk-secret123"
	_ = unstructured.SetNestedSlice(in.Object, entries, "status", "resourceReports")

	structCopy := ProjectSveltosClusterReportStructureCopy(in)
	for _, list := range append(append([]string{}, sveltosReportEntryLists...), "releaseReports") {
		for _, m := range reportMessages(t, structCopy, list) {
			if m != "" {
				t.Errorf("structure copy retained message in %s: %q", list, m)
			}
		}
	}
	if orig := reportMessages(t, in, "resourceReports")[0]; orig != configMapDiff {
		t.Errorf("ProjectSveltosClusterReportStructureCopy mutated input: %q", orig)
	}

	fullCopy := RedactSveltosClusterReportWithCopy(in, func(s string) string {
		return strings.ReplaceAll(s, "sk-secret123", "[REDACTED]")
	})
	got := reportMessages(t, fullCopy, "resourceReports")
	if got[0] != configMapDiff {
		t.Errorf("ConfigMap diff changed: %q", got[0])
	}
	if got[1] != SveltosSecretDiffWithheld {
		t.Errorf("Secret diff not withheld: %q", got[1])
	}
	if got[2] != "webhook rejected token=[REDACTED]" {
		t.Errorf("non-diff Secret message not redacted: %q", got[2])
	}

	secretSourceCopy := RedactSveltosClusterReportSecretSourceCopy(in)
	ssGot := reportMessages(t, secretSourceCopy, "resourceReports")
	if ssGot[0] != SveltosSecretSourceWithheld {
		t.Errorf("ConfigMap diff not withheld under secretSource: %q", ssGot[0])
	}
	if ssGot[1] != SveltosSecretDiffWithheld {
		t.Errorf("Secret diff should remain secret-withheld under secretSource: %q", ssGot[1])
	}
	if ssGot[2] != SveltosSecretSourceWithheld {
		t.Errorf("Sveltos message not withheld under secretSource: %q", ssGot[2])
	}
	ssRel := reportMessages(t, secretSourceCopy, "releaseReports")
	if ssRel[0] != SveltosValuesDiffWithheld {
		t.Errorf("Helm values diff should remain values-withheld under secretSource: %q", ssRel[0])
	}
	if ssRel[1] != SveltosSecretSourceWithheld {
		t.Errorf("Helm status message not withheld under secretSource: %q", ssRel[1])
	}
	if orig := reportMessages(t, in, "resourceReports")[0]; orig != configMapDiff {
		t.Errorf("RedactSveltosClusterReportSecretSourceCopy mutated input: %q", orig)
	}
}
