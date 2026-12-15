package context

import (
	"fmt"
	"sort"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

// secretKeyNames returns the stable union of data and stringData keys. Besides
// deterministic MCP output, the union prevents an unusual duplicate key from
// looking like two independently present values in summaries.
func secretKeyNames(secret *corev1.Secret) []string {
	keySet := make(map[string]struct{}, len(secret.Data)+len(secret.StringData))
	for key := range secret.Data {
		keySet[key] = struct{}{}
	}
	for key := range secret.StringData {
		keySet[key] = struct{}{}
	}
	keys := make([]string, 0, len(keySet))
	for key := range keySet {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

// VerbosityLevel controls how much detail is retained when minifying resources.
type VerbosityLevel int

const (
	// LevelSummary produces a typed struct with identity + health at a glance.
	// Used by MCP list_resources.
	LevelSummary VerbosityLevel = iota

	// LevelCompact aggressively prunes spec while keeping diagnostic status.
	// Internal only — used by AssembleContext for RCA with local LLMs.
	LevelCompact

	// LevelDetail keeps full spec with metadata noise and per-type status pruning.
	// Used by MCP get_resource and YAML review.
	LevelDetail
)

// Minify converts a typed K8s resource at the requested verbosity level.
// Summary returns *ResourceSummary, Detail and Compact return map[string]any.
func Minify(obj runtime.Object, level VerbosityLevel) (any, error) {
	// An unstructured object marshals like a typed one but needs the
	// unstructured redaction pass, which the typed path never runs.
	if u, ok := obj.(*unstructured.Unstructured); ok && u != nil {
		if level != LevelSummary && level != LevelDetail && level != LevelCompact {
			return nil, fmt.Errorf("unknown verbosity level: %d", level)
		}
		return MinifyUnstructured(u, level), nil
	}
	switch level {
	case LevelSummary:
		return summarize(obj)
	case LevelDetail:
		return minifyDetail(obj)
	case LevelCompact:
		return minifyCompact(obj)
	default:
		return nil, fmt.Errorf("unknown verbosity level: %d", level)
	}
}

// MinifyUnstructured minifies a CRD/dynamic resource at the requested level.
func MinifyUnstructured(obj *unstructured.Unstructured, level VerbosityLevel) any {
	switch level {
	case LevelSummary:
		return summarizeUnstructured(obj)
	case LevelDetail:
		if secret, ok := coreSecretFromUnstructured(obj); ok {
			return minifySecretDetail(secret)
		}
		return minifyDetailUnstructured(obj.DeepCopy().Object)
	default:
		if secret, ok := coreSecretFromUnstructured(obj); ok {
			return minifySecretCompact(secret)
		}
		return minifyCompactUnstructured(obj.DeepCopy().Object)
	}
}

// IsCoreSecret reports whether obj is a core v1 Secret.
func IsCoreSecret(obj *unstructured.Unstructured) bool {
	if obj == nil {
		return false
	}
	gvk := obj.GroupVersionKind()
	return gvk.Group == "" && gvk.Kind == "Secret"
}

// coreSecretFromUnstructured rebuilds a core v1 Secret from an unstructured
// object so it takes the typed Secret path. Only key names are copied; the
// values are never read.
func coreSecretFromUnstructured(obj *unstructured.Unstructured) (*corev1.Secret, bool) {
	if !IsCoreSecret(obj) {
		return nil, false
	}
	secret := &corev1.Secret{}
	secret.Name = obj.GetName()
	secret.Namespace = obj.GetNamespace()
	secret.Labels = obj.GetLabels()
	secret.Annotations = obj.GetAnnotations()
	if secretType, ok := obj.Object["type"].(string); ok {
		secret.Type = corev1.SecretType(secretType)
	}
	if data, ok := obj.Object["data"].(map[string]any); ok {
		secret.Data = make(map[string][]byte, len(data))
		for key := range data {
			secret.Data[key] = nil
		}
	}
	if stringData, ok := obj.Object["stringData"].(map[string]any); ok {
		secret.StringData = make(map[string]string, len(stringData))
		for key := range stringData {
			secret.StringData[key] = ""
		}
	}
	return secret, true
}

// MinifyList minifies a slice of resources at the requested level.
func MinifyList(objs []runtime.Object, level VerbosityLevel) ([]any, error) {
	results := make([]any, 0, len(objs))
	for _, obj := range objs {
		m, err := Minify(obj, level)
		if err != nil {
			return nil, err
		}
		results = append(results, m)
	}
	return results, nil
}

// MinifyResource is the backward-compatible wrapper. Returns Compact level.
func MinifyResource(obj runtime.Object) (map[string]any, error) {
	result, err := minifyCompact(obj)
	if err != nil {
		return nil, err
	}
	return result, nil
}

// MinifyResourceUnstructured is the backward-compatible wrapper for unstructured resources.
func MinifyResourceUnstructured(obj *unstructured.Unstructured) map[string]any {
	return minifyCompactUnstructured(obj.DeepCopy().Object)
}
