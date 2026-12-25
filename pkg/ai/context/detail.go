package context

import (
	"encoding/json"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/prune"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// minifyDetail strips metadata noise and per-type status noise, but keeps full spec
// and all annotations/labels. For MCP get_resource and YAML review.
func minifyDetail(obj runtime.Object) (map[string]any, error) {
	// Handle Secrets specially — never include data/stringData
	if secret, ok := obj.(*corev1.Secret); ok {
		return minifySecretDetail(secret), nil
	}
	// A dynamic object read through the typed path still needs the CRD
	// redaction, which only the unstructured path runs.
	if u, ok := obj.(*unstructured.Unstructured); ok {
		return minifyDetailUnstructured(u.DeepCopy().Object), nil
	}

	data, err := json.Marshal(obj)
	if err != nil {
		return nil, err
	}

	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, err
	}

	_, pod := obj.(*corev1.Pod)
	pruneMapDetail(m, pod)
	return m, nil
}

// minifyDetailUnstructured applies Detail-level pruning to an unstructured resource.
func minifyDetailUnstructured(obj map[string]any) map[string]any {
	if secret, ok := coreSecretFromUnstructured(&unstructured.Unstructured{Object: obj}); ok {
		return minifySecretDetail(secret)
	}
	pruneMapDetail(obj, isCorePod(obj))
	redactUnstructuredSecrets(obj)
	return obj
}

// redactUnstructuredSecrets redacts inline secret-shaped values in a CRD's
// spec/status, and in a core PodTemplate's template. Core Secret bodies are handled structurally elsewhere; this is
// the only value-level pass that reaches arbitrary CRD specs (e.g. a Traefik
// Middleware basicAuth user) before they go to an LLM.
func redactUnstructuredSecrets(obj map[string]any) {
	redactCredentialFields(obj)
	if spec, ok := obj["spec"]; ok {
		RedactInlineSecrets(spec)
	}
	if status, ok := obj["status"]; ok {
		RedactInlineSecrets(status)
	}
	if template, ok := obj["template"]; ok {
		RedactInlineSecrets(template)
	}
}

// stripK3sHelmValues replaces a k3s HelmChart's or HelmChartConfig's inline
// values with their size: valuesContent, values and set carry chart values, which can
// hold credentials in any key, so pattern redaction is not enough.
func stripK3sHelmValues(obj map[string]any) {
	apiVersion, _ := obj["apiVersion"].(string)
	if resourceid.GroupFromAPIVersion(apiVersion) != "helm.cattle.io" {
		return
	}
	spec, _ := obj["spec"].(map[string]any)
	if values, ok := spec["valuesContent"].(string); ok && strings.TrimSpace(values) != "" {
		spec["valuesContent"] = fmt.Sprintf("[%d lines omitted]", len(strings.Split(strings.TrimRight(values, "\n"), "\n")))
	}
	// An inline chart archive: large, and its default values may hold secrets too.
	if _, ok := spec["chartContent"].(string); ok {
		spec["chartContent"] = "[chart archive omitted]"
	}
	// k3s (wrangler) and kubectl keep a full copy of the applied object in an
	// annotation, values included.
	dropAppliedCopies(obj)
	switch values := spec["values"].(type) {
	case nil:
	case map[string]any:
		spec["values"] = fmt.Sprintf("[%d top-level keys omitted]", len(values))
	default:
		spec["values"] = "[values omitted]"
	}
	if set, ok := spec["set"].(map[string]any); ok {
		keys := make(map[string]any, len(set))
		for k := range set {
			keys[k] = "[omitted]"
		}
		spec["set"] = keys
	}
}

// redactUpgradePlanEnvs blanks every env value of a system-upgrade-controller
// Plan (spec.upgrade.envs, spec.prepare.envs): they are passed to upgrade Jobs
// and can be credentials under any name, so pattern redaction is not enough.
// Names stay, so the model still sees what is configured.
func redactUpgradePlanEnvs(obj map[string]any) {
	apiVersion, _ := obj["apiVersion"].(string)
	if resourceid.GroupFromAPIVersion(apiVersion) != "upgrade.cattle.io" {
		return
	}
	spec, _ := obj["spec"].(map[string]any)
	for _, container := range []string{"upgrade", "prepare"} {
		c, _ := spec[container].(map[string]any)
		envs, _ := c["envs"].([]any)
		for _, e := range envs {
			if env, ok := e.(map[string]any); ok {
				if _, has := env["value"]; has {
					dropAppliedCopies(obj)
					env["value"] = "[REDACTED]"
				}
			}
		}
	}
}

// redactSecretFindings blanks the matched text of secret-scan findings (Trivy
// Operator's ExposedSecretReport: report.secrets[].match, plus the code lines
// around it). The finding's rule, target and severity stay: they say what was
// found where without repeating the secret.
func redactSecretFindings(obj map[string]any) {
	report, _ := obj["report"].(map[string]any)
	secrets, _ := report["secrets"].([]any)
	for _, item := range secrets {
		finding, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if _, ok := finding["match"]; ok {
			finding["match"] = "[REDACTED]"
		}
		delete(finding, "code")
	}
}

func pruneMapDetail(m map[string]any, pod bool) {
	if meta, ok := m["metadata"].(map[string]any); ok {
		if annotations, ok := meta["annotations"].(map[string]any); ok {
			omitLastApplied(annotations)
		}
	}
	// Metadata/spec/container key drops via the shared profiles (annotations
	// NOT filtered at Detail level). Per-container conditional pruning
	// (imagePullPolicy rule, env redaction) can't be a path drop — below.
	prune.ApplyInPlace(m, detailBaseProfile)
	if pod {
		prune.ApplyInPlace(m, detailPodProfile)
	}
	prunePodSchedulingDefaults(m, pod)
	pruneSpecElements(m)

	kind, _ := m["kind"].(string)
	if p, ok := statusProfileByKind[strings.ToLower(kind)]; ok {
		prune.ApplyInPlace(m, p)
	}
	decodeCertificateSigningRequest(m)
}

// pruneSpecElements handles what the shared profiles can't: conditional
// per-element pruning inside container slices (unconditional key drops ride
// detailBaseProfile's Drop + ElementDrops).
func pruneSpecElements(m map[string]any) {
	forEachContainer(m, pruneContainerConditional)
	sanitizeSpecEnvLists(m, false)
}

func minifySecretDetail(secret *corev1.Secret) map[string]any {
	result := map[string]any{
		"kind":      "Secret",
		"name":      secret.Name,
		"namespace": secret.Namespace,
		"type":      string(secret.Type),
		"keys":      secretKeyNames(secret),
	}

	if secret.Immutable != nil {
		result["immutable"] = *secret.Immutable
	}
	if len(secret.Labels) > 0 {
		result["labels"] = secret.Labels
	}
	if len(secret.Annotations) > 0 {
		annotations := make(map[string]any, len(secret.Annotations))
		for key, value := range secret.Annotations {
			annotations[key] = value
		}
		omitLastApplied(annotations)
		result["annotations"] = annotations
	}

	return result
}

// dropAppliedCopies removes the copies of obj in its annotations, where the
// fields that only we know as credentials are still readable.
func dropAppliedCopies(obj map[string]any) {
	metadata, _ := obj["metadata"].(map[string]any)
	annotations, _ := metadata["annotations"].(map[string]any)
	delete(annotations, wranglerAppliedAnnotation)
	delete(annotations, corev1.LastAppliedConfigAnnotation)
}

// isAppliedManifestAnnotation reports whether key names an annotation that
// holds a full copy of an applied manifest (kubectl's last-applied, Rancher
// wrangler's objectset). Such a copy repeats values that redaction hides in
// the live fields.
func isAppliedManifestAnnotation(key string) bool {
	return key == corev1.LastAppliedConfigAnnotation || key == wranglerAppliedAnnotation
}

const wranglerAppliedAnnotation = "objectset.rio.cattle.io/applied"

// omitLastApplied replaces each applied-manifest annotation with its size. The copy repeats values that redaction
// hides in the live fields (a Secret's stringData, sensitive env values,
// credential keys in a custom resource). The note keeps the fact that the
// object was created with kubectl apply.
func omitLastApplied(annotations map[string]any) {
	for key, value := range annotations {
		if isAppliedManifestAnnotation(key) {
			text, _ := value.(string)
			annotations[key] = fmt.Sprintf("[%d bytes omitted]", len(text))
		}
	}
}
