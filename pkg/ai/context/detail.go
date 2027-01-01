package context

import (
	"encoding/json"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/skyhook-io/radar/pkg/prune"
	"github.com/skyhook-io/radar/pkg/redaction"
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
	redaction.RedactCloudInit(m) // a ConfigMap can hold a VM manifest
	return m, nil
}

// minifyDetailUnstructured applies Detail-level pruning to an unstructured resource.
func minifyDetailUnstructured(obj map[string]any) map[string]any {
	if secret, ok := coreSecretFromUnstructured(&unstructured.Unstructured{Object: obj}); ok {
		return minifySecretDetail(secret)
	}
	pruneMapDetail(obj, isCorePod(obj))
	redaction.RedactUnstructuredSecrets(obj)
	return obj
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
		redaction.RedactCloudInit(annotations)
		result["annotations"] = annotations
	}

	return result
}

// omitLastApplied replaces each applied-manifest annotation with its size. The copy repeats values that redaction
// hides in the live fields (a Secret's stringData, sensitive env values,
// credential keys in a custom resource). The note keeps the fact that the
// object was created with kubectl apply.
func omitLastApplied(annotations map[string]any) {
	for key, value := range annotations {
		if redaction.IsAppliedManifestAnnotation(key) {
			text, _ := value.(string)
			annotations[key] = fmt.Sprintf("[%d bytes omitted]", len(text))
		}
	}
}
