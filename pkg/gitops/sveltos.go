package gitops

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

// Sveltos identifiers and pause write outcome values.
const (
	SveltosConfigGroup                       = "config.projectsveltos.io"
	SveltosPauseAnnotation                   = "profile.projectsveltos.io/paused"
	SveltosKindClusterProfile                = "ClusterProfile"
	SveltosKindProfile                       = "Profile"
	SveltosPauseOutcomeApplied               = "applied"
	SveltosPauseOutcomeAlreadyInDesiredState = "alreadyInDesiredState"
)

// SveltosKindEntry maps a Sveltos profile kind to its GVR, canonical Kind, and scope.
type SveltosKindEntry struct {
	GVR        schema.GroupVersionResource
	Kind       string
	Namespaced bool
}

var sveltosProfileKinds = map[string]SveltosKindEntry{
	"clusterprofile": {
		GVR:        schema.GroupVersionResource{Group: SveltosConfigGroup, Version: "v1beta1", Resource: "clusterprofiles"},
		Kind:       SveltosKindClusterProfile,
		Namespaced: false,
	},
	"profile": {
		GVR:        schema.GroupVersionResource{Group: SveltosConfigGroup, Version: "v1beta1", Resource: "profiles"},
		Kind:       SveltosKindProfile,
		Namespaced: true,
	},
}

// ResolveSveltosKind resolves any form (singular, plural, any case) of a
// Sveltos profile kind (ClusterProfile or Profile).
func ResolveSveltosKind(kind string) (SveltosKindEntry, error) {
	k := strings.ToLower(strings.TrimSpace(kind))
	if entry, ok := sveltosProfileKinds[k]; ok {
		return entry, nil
	}
	for _, entry := range sveltosProfileKinds {
		if entry.GVR.Resource == k {
			return entry, nil
		}
	}
	return SveltosKindEntry{}, fmt.Errorf("%w: %q (must be ClusterProfile or Profile)", ErrInvalidSveltosKind, kind)
}

// Served returns the entry with the version the cluster serves; a nil resolver
// or an undiscovered kind keeps the default version.
func (e SveltosKindEntry) Served(resolve FluxGVRResolver) SveltosKindEntry {
	if resolve == nil {
		return e
	}
	if gvr, ok := resolve(e.GVR.Group, e.Kind); ok && gvr.Resource == e.GVR.Resource {
		e.GVR = gvr
	}
	return e
}

// SveltosPauseOptions binds a pause write to the reviewed object identity and version.
type SveltosPauseOptions struct {
	ExpectedResourceVersion string
	ExpectedUID             string
}

// SveltosPauseOutcome reports the write result and the resulting reconciliation state.
type SveltosPauseOutcome struct {
	Outcome                string `json:"outcome"`
	UID                    string `json:"uid,omitempty"`
	ResourceVersion        string `json:"resourceVersion"`
	Paused                 bool   `json:"paused"`
	PauseAnnotationPresent bool   `json:"pauseAnnotationPresent"`
	PauseState             string `json:"pauseState"`
	ReconciliationLabel    string `json:"reconciliationLabel,omitempty"`
}

// SveltosProfilePauseState returns the reconciliation pause lifecycle state,
// human-readable label, and whether reconciliation is paused/suspended for a
// ClusterProfile or Profile.
func SveltosProfilePauseState(profile *unstructured.Unstructured) (state, label string, paused, annPresent bool) {
	if profile == nil {
		return "active", "", false, false
	}
	_, annPresent = profile.GetAnnotations()[SveltosPauseAnnotation]
	suspended, _, _ := unstructured.NestedBool(profile.Object, "status", "reconciliationSuspended")
	reason, _, _ := unstructured.NestedString(profile.Object, "status", "suspensionReason")
	paused = annPresent || suspended
	if suspended {
		if reason == "ClusterProfile is paused" || reason == "Profile is paused" {
			if annPresent {
				return "paused", "Paused", paused, annPresent
			}
			return "resumeRequested", "Resume requested", paused, annPresent
		}
		return "suspended", "Suspended", paused, annPresent
	}
	if annPresent {
		// Sveltos v1.18 Profile reconciler returns before persisting status,
		// so the annotation is the only evidence of a paused Profile.
		if profile.GetKind() == SveltosKindProfile {
			return "paused", "Paused", paused, annPresent
		}
		return "pauseRequested", "Pause requested", paused, annPresent
	}
	return "active", "", paused, annPresent
}

// SveltosPauseResult holds the pause outcome and the profile read back from Kubernetes.
type SveltosPauseResult struct {
	OperationResult
	UID                    string
	ResourceVersion        string
	PauseAnnotationPresent bool
	Terminating            bool
	Outcome                SveltosPauseOutcome
	Profile                *unstructured.Unstructured
}

// SetSveltosProfilePaused reads a Sveltos ClusterProfile or Profile and updates
// only its pause annotation with a resourceVersion-bound merge patch. Reviewed
// ExpectedUID and ExpectedResourceVersion are checked before terminating or
// no-op verdicts so stale or recreated profiles always fail with ErrVersionChanged.
// After patching, the stored annotation is verified to match paused; any
// separate controller suspension stays distinct from the annotation outcome.
func SetSveltosProfilePaused(
	ctx context.Context,
	dynClient dynamic.Interface,
	entry SveltosKindEntry,
	namespace, name string,
	paused bool,
	opts SveltosPauseOptions,
) (SveltosPauseResult, error) {
	if entry.GVR.Group != SveltosConfigGroup ||
		(entry.Kind != SveltosKindClusterProfile && entry.Kind != SveltosKindProfile) {
		return SveltosPauseResult{}, fmt.Errorf("%w: %q", ErrInvalidSveltosKind, entry.Kind)
	}
	if !entry.Namespaced {
		namespace = ""
	}
	target := name
	if namespace != "" {
		target = namespace + "/" + name
	}

	profile, err := dynClient.Resource(entry.GVR).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		err = ClassifyPermissionError(err, "get", entry.GVR, namespace, name)
		switch {
		case apierrors.IsNotFound(err):
			return SveltosPauseResult{}, fmt.Errorf("Sveltos %s %s not found: %w", entry.Kind, target, err)
		case apierrors.IsConflict(err):
			return SveltosPauseResult{}, fmt.Errorf("%w: %w", ErrVersionChanged, err)
		default:
			return SveltosPauseResult{}, fmt.Errorf("failed to get Sveltos %s %s: %w", entry.Kind, target, err)
		}
	}

	if opts.ExpectedUID != "" && string(profile.GetUID()) != opts.ExpectedUID {
		return SveltosPauseResult{}, ErrVersionChanged
	}
	if opts.ExpectedResourceVersion != "" && profile.GetResourceVersion() != opts.ExpectedResourceVersion {
		return SveltosPauseResult{}, ErrVersionChanged
	}

	_, currentlyPaused := profile.GetAnnotations()[SveltosPauseAnnotation]
	terminating := false
	if timestamp := profile.GetDeletionTimestamp(); timestamp != nil && !timestamp.IsZero() {
		terminating = true
		if paused || !currentlyPaused {
			return SveltosPauseResult{}, fmt.Errorf("Sveltos %s %s is being deleted: %w", entry.Kind, target, ErrResourceTerminating)
		}
	}

	if currentlyPaused == paused {
		return buildSveltosPauseResult(entry, namespace, name, profile, paused, true, terminating), nil
	}

	var value any
	if paused {
		value = "true"
	}
	patchBytes, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"resourceVersion": profile.GetResourceVersion(),
			"annotations":     map[string]any{SveltosPauseAnnotation: value},
		},
	})
	if err != nil {
		return SveltosPauseResult{}, fmt.Errorf("failed to marshal patch: %w", err)
	}

	updated, err := dynClient.Resource(entry.GVR).Namespace(namespace).Patch(
		ctx, name, types.MergePatchType, patchBytes, metav1.PatchOptions{},
	)
	if err != nil {
		err = ClassifyPermissionError(err, "patch", entry.GVR, namespace, name)
		var admission *AdmissionDenied
		switch {
		case errors.As(err, &admission):
			return SveltosPauseResult{}, fmt.Errorf("failed to update Sveltos %s %s: %w", entry.Kind, target, err)
		case apierrors.IsNotFound(err):
			return SveltosPauseResult{}, fmt.Errorf("Sveltos %s %s not found: %w", entry.Kind, target, err)
		case apierrors.IsConflict(err):
			return SveltosPauseResult{}, fmt.Errorf("%w: %w", ErrVersionChanged, err)
		default:
			return SveltosPauseResult{}, fmt.Errorf("failed to update Sveltos %s %s: %w", entry.Kind, target, err)
		}
	}

	_, storedPaused := updated.GetAnnotations()[SveltosPauseAnnotation]
	if storedPaused != paused {
		rv := updated.GetResourceVersion()
		if paused {
			return SveltosPauseResult{}, fmt.Errorf("%w: Kubernetes returned Sveltos %s %s without the pause annotation (resourceVersion %s)", ErrPauseMutationNotApplied, entry.Kind, target, rv)
		}
		return SveltosPauseResult{}, fmt.Errorf("%w: Kubernetes returned Sveltos %s %s with the pause annotation still set (resourceVersion %s)", ErrPauseMutationNotApplied, entry.Kind, target, rv)
	}

	return buildSveltosPauseResult(entry, namespace, name, updated, paused, false, terminating), nil
}

func buildSveltosPauseResult(
	entry SveltosKindEntry,
	namespace, name string,
	profile *unstructured.Unstructured,
	requestedPaused, noChange, terminating bool,
) SveltosPauseResult {
	stored := profile
	if stored != nil && (stored.GetAPIVersion() == "" || stored.GetKind() == "") {
		copyObj := stored.DeepCopy()
		if copyObj.GetAPIVersion() == "" {
			copyObj.SetAPIVersion(entry.GVR.GroupVersion().String())
		}
		if copyObj.GetKind() == "" {
			copyObj.SetKind(entry.Kind)
		}
		stored = copyObj
	}

	pauseState, reconLabel, isPaused, ann := SveltosProfilePauseState(stored)
	var (
		uid       string
		rv        string
		operation = "pause"
	)
	if !requestedPaused {
		operation = "resume"
	}
	if stored != nil {
		uid = string(stored.GetUID())
		rv = stored.GetResourceVersion()
	}

	outcomeKind := SveltosPauseOutcomeApplied
	if noChange {
		outcomeKind = SveltosPauseOutcomeAlreadyInDesiredState
	}
	outcome := SveltosPauseOutcome{
		Outcome:                outcomeKind,
		UID:                    uid,
		ResourceVersion:        rv,
		Paused:                 isPaused,
		PauseAnnotationPresent: ann,
		PauseState:             pauseState,
		ReconciliationLabel:    reconLabel,
	}

	target := name
	if namespace != "" {
		target = namespace + "/" + name
	}
	var message string
	switch {
	case requestedPaused && noChange:
		message = fmt.Sprintf("The pause annotation was already set on Sveltos %s %s (resourceVersion %s). Profile edits wait until you resume, new matching clusters get nothing, and existing clusters keep reconciling the last profile configuration they received (changes to already-referenced ConfigMaps or Secrets, retries, and enabled drift correction continue).", entry.Kind, target, rv)
	case requestedPaused:
		message = fmt.Sprintf("Set the pause annotation on Sveltos %s %s (resourceVersion %s); Sveltos stops applying profile changes once its controller sees it. Profile edits wait until you resume, new matching clusters get nothing, and existing clusters keep reconciling the last profile configuration they received (changes to already-referenced ConfigMaps or Secrets, retries, and enabled drift correction continue).", entry.Kind, target, rv)
	case noChange:
		message = fmt.Sprintf("The pause annotation was already absent on Sveltos %s %s (resourceVersion %s).", entry.Kind, target, rv)
	case terminating:
		message = fmt.Sprintf("Removed the pause annotation from Sveltos %s %s (resourceVersion %s). Sveltos can now finish deleting this profile and clean up once its controller sees the change; any separate controller suspension stays in place.", entry.Kind, target, rv)
	default:
		message = fmt.Sprintf("Removed the pause annotation from Sveltos %s %s (resourceVersion %s). Sveltos resumes matching clusters and applying the current profile in its sync mode once its controller sees the change (including cleanup of former targets); any separate controller suspension stays in place.", entry.Kind, target, rv)
	}

	return SveltosPauseResult{
		OperationResult: OperationResult{
			Message:   message,
			Operation: operation,
			Tool:      "sveltos",
			Kind:      entry.Kind,
			Namespace: namespace,
			Name:      name,
			NoChange:  noChange,
		},
		UID:                    uid,
		ResourceVersion:        rv,
		PauseAnnotationPresent: ann,
		Terminating:            terminating,
		Outcome:                outcome,
		Profile:                stored,
	}
}
