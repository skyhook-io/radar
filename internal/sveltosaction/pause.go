package sveltosaction

import (
	"context"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/skyhook-io/radar/internal/integration"
	"github.com/skyhook-io/radar/pkg/sveltos"
)

const (
	KindClusterProfile = "ClusterProfile"
	KindProfile        = "Profile"
)

var (
	ErrInvalidKind    = errors.New("invalid Sveltos profile kind")
	ErrNotFound       = errors.New("Sveltos profile not found")
	ErrReadForbidden  = errors.New("no access to this Sveltos profile")
	ErrPatchForbidden = errors.New("no access to change this Sveltos profile")
	ErrVersionChanged = errors.New("the profile changed since you opened it; review it again")
	ErrTerminating    = errors.New("the profile is being deleted")
	ErrReadFailed     = errors.New("could not read the profile")
	ErrPatchFailed    = errors.New("could not change the profile")
)

type PauseResult struct {
	ResourceVersion         string
	Paused                  bool
	NoChange                bool
	Terminating             bool
	ReconciliationSuspended bool
}

// SetProfilePaused reads a Sveltos ClusterProfile or Profile and updates only
// its pause annotation with a resourceVersion-bound merge patch. When
// expectedResourceVersion is empty, the patch still binds to the version read
// so a concurrent edit fails with ErrVersionChanged rather than overwriting.
// A terminating profile can only be resumed while paused so Sveltos can finish
// deletion and cleanup.
func SetProfilePaused(
	ctx context.Context,
	client dynamic.Interface,
	kind, namespace, name, expectedResourceVersion string,
	paused bool,
) (PauseResult, error) {
	var resource string
	switch kind {
	case KindClusterProfile:
		resource = "clusterprofiles"
		namespace = ""
	case KindProfile:
		resource = "profiles"
	default:
		return PauseResult{}, fmt.Errorf("%w: %q", ErrInvalidKind, kind)
	}

	gvr := schema.GroupVersionResource{Group: sveltos.ConfigGroup, Version: "v1beta1", Resource: resource}
	profile, err := client.Resource(gvr).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		switch {
		case apierrors.IsNotFound(err):
			return PauseResult{}, fmt.Errorf("%w: %w", ErrNotFound, err)
		case apierrors.IsForbidden(err):
			return PauseResult{}, fmt.Errorf("%w: %w", ErrReadForbidden, err)
		case apierrors.IsConflict(err):
			return PauseResult{}, fmt.Errorf("%w: %w", ErrVersionChanged, err)
		default:
			return PauseResult{}, fmt.Errorf("%w: %w", ErrReadFailed, err)
		}
	}

	_, currentlyPaused := profile.GetAnnotations()[sveltos.PauseAnnotation]
	suspended, _, _ := unstructured.NestedBool(profile.Object, "status", "reconciliationSuspended")
	terminating := false
	if timestamp := profile.GetDeletionTimestamp(); timestamp != nil && !timestamp.IsZero() {
		terminating = true
		if paused || !currentlyPaused {
			return PauseResult{}, ErrTerminating
		}
	}

	if currentlyPaused == paused {
		return PauseResult{
			ResourceVersion:         profile.GetResourceVersion(),
			Paused:                  currentlyPaused,
			NoChange:                true,
			Terminating:             terminating,
			ReconciliationSuspended: suspended,
		}, nil
	}

	if expectedResourceVersion != "" && profile.GetResourceVersion() != expectedResourceVersion {
		return PauseResult{}, ErrVersionChanged
	}

	var value any
	if paused {
		value = "true"
	}
	updated, err := integration.ApplyVersionedMergePatch(ctx, client, gvr, profile, map[string]any{
		"metadata": map[string]any{"annotations": map[string]any{sveltos.PauseAnnotation: value}},
	})
	if err != nil {
		switch {
		case apierrors.IsNotFound(err):
			return PauseResult{}, fmt.Errorf("%w: %w", ErrNotFound, err)
		case apierrors.IsForbidden(err):
			return PauseResult{}, fmt.Errorf("%w: %w", ErrPatchForbidden, err)
		case apierrors.IsConflict(err):
			return PauseResult{}, fmt.Errorf("%w: %w", ErrVersionChanged, err)
		default:
			return PauseResult{}, fmt.Errorf("%w: %w", ErrPatchFailed, err)
		}
	}

	_, resultPaused := updated.GetAnnotations()[sveltos.PauseAnnotation]
	resultSuspended, _, _ := unstructured.NestedBool(updated.Object, "status", "reconciliationSuspended")
	return PauseResult{
		ResourceVersion:         updated.GetResourceVersion(),
		Paused:                  resultPaused,
		Terminating:             terminating,
		ReconciliationSuspended: resultSuspended,
	}, nil
}
