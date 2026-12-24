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
	SveltosPauseOutcomeAlreadyInDesiredState = "already_in_desired_state"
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

// SveltosPauseOptions binds a write to the reviewed UID and, for resume, generation.
type SveltosPauseOptions struct {
	ExpectedUID        string
	ExpectedGeneration *int64
}

// SveltosPauseOutcome reports the write result and the resulting reconciliation state.
type SveltosPauseOutcome struct {
	Outcome                string            `json:"outcome"`
	PauseAnnotationPresent bool              `json:"pauseAnnotationPresent"`
	PauseState             SveltosPauseState `json:"pauseState"`
}

// SveltosPauseState describes the reconciliation pause lifecycle of a profile.
type SveltosPauseState string

const (
	PauseActive          SveltosPauseState = "active"
	PausePaused          SveltosPauseState = "paused"
	PauseRequested       SveltosPauseState = "pause_requested"
	PauseResumeRequested SveltosPauseState = "resume_requested"
	PauseSuspended       SveltosPauseState = "suspended"
)

// SveltosProfilePauseState returns the reconciliation pause lifecycle state,
// human-readable label, and whether reconciliation is paused/suspended for a
// ClusterProfile or Profile.
func SveltosProfilePauseState(profile *unstructured.Unstructured) (state SveltosPauseState, label string, paused, annPresent bool) {
	if profile == nil {
		return PauseActive, "", false, false
	}
	_, annPresent = profile.GetAnnotations()[SveltosPauseAnnotation]
	suspended, _, _ := unstructured.NestedBool(profile.Object, "status", "reconciliationSuspended")
	reason, _, _ := unstructured.NestedString(profile.Object, "status", "suspensionReason")
	paused = annPresent || suspended
	if suspended {
		if reason == "ClusterProfile is paused" || reason == "Profile is paused" {
			if annPresent {
				return PausePaused, "Paused", paused, annPresent
			}
			return PauseResumeRequested, "Resume requested", paused, annPresent
		}
		return PauseSuspended, "Suspended", paused, annPresent
	}
	if annPresent {
		return PauseRequested, "Pause requested", paused, annPresent
	}
	return PauseActive, "", paused, annPresent
}

// SveltosPauseResult holds the verified pause outcome.
type SveltosPauseResult struct {
	OperationResult
	Outcome SveltosPauseOutcome
}

// SetSveltosProfilePaused writes only the pause annotation. The live resource
// version guards the patch, while the reviewed UID and resume generation allow
// a retry after a status update. The returned annotation is verified.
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

	resource := dynClient.Resource(entry.GVR).Namespace(namespace)
	for attempt := 0; ; attempt++ {
		profile, err := resource.Get(ctx, name, metav1.GetOptions{})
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
		if !paused && opts.ExpectedGeneration != nil && profile.GetGeneration() != *opts.ExpectedGeneration {
			return SveltosPauseResult{}, ErrVersionChanged
		}

		_, currentlyPaused := profile.GetAnnotations()[SveltosPauseAnnotation]
		if timestamp := profile.GetDeletionTimestamp(); timestamp != nil && !timestamp.IsZero() && (paused || !currentlyPaused) {
			return SveltosPauseResult{}, fmt.Errorf("Sveltos %s %s is being deleted: %w", entry.Kind, target, ErrResourceTerminating)
		}

		if currentlyPaused == paused {
			return buildSveltosPauseResult(entry, namespace, name, profile, paused, true), nil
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

		updated, err := resource.Patch(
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
				if attempt == 0 {
					continue
				}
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

		return buildSveltosPauseResult(entry, namespace, name, updated, paused, false), nil
	}
}

func buildSveltosPauseResult(
	entry SveltosKindEntry,
	namespace, name string,
	profile *unstructured.Unstructured,
	requestedPaused, noChange bool,
) SveltosPauseResult {
	pauseState, reconLabel, _, ann := SveltosProfilePauseState(profile)
	operation := "pause"
	if !requestedPaused {
		operation = "resume"
	}

	outcomeKind := SveltosPauseOutcomeApplied
	if noChange {
		outcomeKind = SveltosPauseOutcomeAlreadyInDesiredState
	}
	outcome := SveltosPauseOutcome{
		Outcome:                outcomeKind,
		PauseAnnotationPresent: ann,
		PauseState:             pauseState,
	}

	target := name
	if namespace != "" {
		target = namespace + "/" + name
	}
	change := "Removed the pause annotation from"
	switch {
	case requestedPaused && noChange:
		change = "The pause annotation was already set on"
	case requestedPaused:
		change = "Set the pause annotation on"
	case noChange:
		change = "The pause annotation was already absent on"
	}
	message := fmt.Sprintf("%s Sveltos %s %s.", change, entry.Kind, target)
	if reconLabel != "" {
		message += " Reconciliation: " + reconLabel + "."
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

		Outcome: outcome,
	}
}
