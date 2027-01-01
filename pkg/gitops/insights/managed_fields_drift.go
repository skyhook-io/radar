package insights

import (
	"encoding/json"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
)

var argoManagedFieldManagers = []string{"argocd-controller", "argocd-application-controller"}

// computeDrift keeps the annotation comparison authoritative when
// last-applied exists. managedFields is only a fallback for resources without
// that annotation, such as SSA and Helm-installed objects.
func computeDrift(live *unstructured.Unstructured, ignorePointers, managerNames []string) *Drift {
	if live == nil {
		return nil
	}
	if live.GetAnnotations()[kubectlLastAppliedAnnotation] != "" {
		return computeDriftFromLastApplied(live, ignorePointers)
	}
	return computeDriftFromManagedFields(live, managerNames, ignorePointers)
}

// computeDriftFromManagedFields projects the live spec onto fields currently
// owned by one of managerNames, then diffs that projection against the full
// live spec after the same defaulting and generated-field normalization as the
// annotation path. Owned values come from live itself, so entries are fields
// outside that ownership whose live value differs from its default.
//
// This is ownership drift, not a reconstruction of desired Git state. It
// cannot recover a removed desired field, a value overwritten before the
// observation, or fields co-owned by another manager.
func computeDriftFromManagedFields(live *unstructured.Unstructured, managerNames, ignorePointers []string) *Drift {
	if live == nil || len(managerNames) == 0 {
		return nil
	}
	liveSpec, found, err := unstructured.NestedMap(live.Object, "spec")
	if err != nil || !found || len(liveSpec) == 0 {
		return nil
	}
	allowed := make(map[string]bool, len(managerNames))
	for _, manager := range managerNames {
		allowed[manager] = true
	}
	managedFields, found, err := unstructured.NestedSlice(live.Object, "metadata", "managedFields")
	if err != nil || !found {
		return nil
	}

	ownedSpec := map[string]any{}
	hasGitOpsOwner := false
	for _, rawEntry := range managedFields {
		entry, ok := rawEntry.(map[string]any)
		if !ok {
			continue
		}
		manager, _ := entry["manager"].(string)
		subresource, _ := entry["subresource"].(string)
		if !allowed[manager] || subresource != "" {
			continue
		}
		fields, ok := entry["fieldsV1"].(map[string]any)
		if !ok {
			continue
		}
		spec, ok := fields["f:spec"].(map[string]any)
		if !ok {
			continue
		}
		if !mergeOwnedFieldTree(ownedSpec, spec) {
			return nil
		}
		hasGitOpsOwner = true
	}
	if !hasGitOpsOwner {
		return nil
	}

	projected, ok := projectOwnedValue(ownedSpec, liveSpec)
	if !ok {
		return nil
	}
	desiredSpec, ok := projected.(map[string]any)
	if !ok {
		return nil
	}
	desiredObj := map[string]any{
		"apiVersion": live.GetAPIVersion(),
		"kind":       live.GetKind(),
		"spec":       runtime.DeepCopyJSONValue(desiredSpec),
	}
	desiredSpec, liveSpec = normalizeDriftSpecs(desiredObj, live)
	entries := diffValues("spec", desiredSpec, liveSpec, nil)
	if kind := builtinKind(live.Object); len(kindServerAssignedPaths[kind]) > 0 {
		entries = filterIgnoredPaths(entries, kindServerAssignedPaths[kind])
	}
	entries = filterIgnoredPaths(entries, ignorePointers)
	if len(entries) == 0 {
		return nil
	}
	entries, truncated := sortAndCapDriftEntries(entries)
	return &Drift{
		Entries:   entries,
		Source:    DriftSourceManagedFields,
		Truncated: truncated,
	}
}

func cloneOwnedFieldTree(src map[string]any) (map[string]any, bool) {
	out := make(map[string]any, len(src))
	for key, rawChild := range src {
		child, ok := rawChild.(map[string]any)
		if !ok {
			return nil, false
		}
		cloned, ok := cloneOwnedFieldTree(child)
		if !ok {
			return nil, false
		}
		out[key] = cloned
	}
	return out, true
}

func mergeOwnedFieldTree(dst, src map[string]any) bool {
	for key, rawChild := range src {
		child, ok := rawChild.(map[string]any)
		if !ok {
			return false
		}
		if existingRaw, exists := dst[key]; exists {
			existing, ok := existingRaw.(map[string]any)
			if !ok || !mergeOwnedFieldTree(existing, child) {
				return false
			}
			continue
		}
		cloned, ok := cloneOwnedFieldTree(child)
		if !ok {
			return false
		}
		dst[key] = cloned
	}
	return true
}

type keyedFieldEntry struct {
	identity map[string]any
	fields   map[string]any
}

// projectOwnedValue rebuilds the part of live covered by a fieldsV1 subtree.
// Map entries are filtered to the named fields. Keyed list entries keep their
// live positions so existing index-based diff paths stay aligned; an item no
// entry matches becomes nil on the desired side and therefore an added entry.
func projectOwnedValue(node map[string]any, live any) (any, bool) {
	fields := map[string]map[string]any{}
	var keyed []keyedFieldEntry
	hasSelector := false
	for key, rawChild := range node {
		if key == "." {
			continue
		}
		child, ok := rawChild.(map[string]any)
		if !ok {
			return nil, false
		}
		switch {
		case strings.HasPrefix(key, "f:"):
			fields[strings.TrimPrefix(key, "f:")] = child
			hasSelector = true
		case strings.HasPrefix(key, "k:"):
			var identity map[string]any
			if err := json.Unmarshal([]byte(strings.TrimPrefix(key, "k:")), &identity); err != nil || len(identity) == 0 {
				return nil, false
			}
			keyed = append(keyed, keyedFieldEntry{identity: identity, fields: child})
			hasSelector = true
		default:
			// FieldsV1 may use set/index members or a newer shape we do not
			// understand. Trust that subtree instead of turning it into drift.
			return live, true
		}
	}
	if !hasSelector {
		return live, true
	}

	switch value := live.(type) {
	case map[string]any:
		if len(keyed) > 0 {
			return live, true
		}
		out := make(map[string]any, len(fields))
		for name, child := range fields {
			liveChild, exists := value[name]
			if !exists {
				continue
			}
			projected, ok := projectOwnedValue(child, liveChild)
			if !ok {
				return nil, false
			}
			out[name] = projected
		}
		return out, true
	case []any:
		if len(fields) > 0 {
			return live, true
		}
		out := make([]any, len(value))
		for i, item := range value {
			for _, entry := range keyed {
				if !keyedItemMatches(item, entry.identity) {
					continue
				}
				projected, ok := projectOwnedValue(entry.fields, item)
				if !ok {
					return nil, false
				}
				out[i] = projected
				break
			}
		}
		return out, true
	default:
		return live, true
	}
}

func keyedItemMatches(item any, identity map[string]any) bool {
	fields, ok := item.(map[string]any)
	if !ok {
		return false
	}
	for key, want := range identity {
		got, exists := fields[key]
		if !exists || jsonString(got) != jsonString(want) {
			return false
		}
	}
	return true
}
