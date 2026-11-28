package k8score

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/workloadrestart"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
)

const (
	ExternalSecretAPIGroup            = "external-secrets.io"
	ExternalSecretResource            = "externalsecrets"
	ExternalSecretForceSyncAnnotation = "force-sync"
)

var (
	ErrExternalSecretUnsupportedGVR     = errors.New("unsupported ExternalSecret API resource")
	ErrExternalSecretTerminating        = errors.New("ExternalSecret is terminating")
	ErrExternalSecretRefreshUnsupported = errors.New("ExternalSecret refresh policy does not support manual force-sync")
	ErrExternalSecretUIDMismatch        = errors.New("ExternalSecret UID does not match the target")
	ErrExternalSecretMarkerNotStored    = errors.New("Kubernetes did not store the requested force-sync annotation")
)

// ExternalSecretRefreshRequest targets one discovered external-secrets.io
// ExternalSecret for manual force-sync via metadata.annotations["force-sync"].
type ExternalSecretRefreshRequest struct {
	GVR             schema.GroupVersionResource
	Namespace       string
	Name            string
	UID             types.UID
	ResourceVersion string
	Now             time.Time
}

// ExternalSecretSyncStatus reports the controller's observed sync status from
// the ExternalSecret's status subresource, kept separate from API-server
// admission of the force-sync annotation.
type ExternalSecretSyncStatus struct {
	Ready                 string `json:"ready,omitempty"`
	Reason                string `json:"reason,omitempty"`
	Message               string `json:"message,omitempty"`
	RefreshTime           string `json:"refreshTime,omitempty"`
	SyncedResourceVersion string `json:"syncedResourceVersion,omitempty"`
}

// ExternalSecretRefreshResult reports admission of the force-sync annotation
// separately from asynchronous External Secrets Operator reconciliation.
type ExternalSecretRefreshResult struct {
	APIVersion         string                   `json:"apiVersion"`
	Namespace          string                   `json:"namespace"`
	Name               string                   `json:"name"`
	UID                types.UID                `json:"uid"`
	ResourceVersion    string                   `json:"resourceVersion"`
	ForceSyncMarker    string                   `json:"forceSyncMarker"`
	PatchAdmitted      bool                     `json:"patchAdmitted"`
	ObservedSyncStatus ExternalSecretSyncStatus `json:"observedSyncStatus"`
}

// CheckExternalSecretRefreshable validates terminating state and current
// External Secrets Operator refreshPolicy/refreshInterval semantics so callers
// avoid advertising or executing force-sync when ESO will ignore it.
func CheckExternalSecretRefreshable(obj *unstructured.Unstructured) error {
	if obj == nil {
		return errors.New("ExternalSecret is required")
	}
	if obj.GetKind() != "ExternalSecret" {
		return fmt.Errorf("expected Kind ExternalSecret, got %q", obj.GetKind())
	}
	if !obj.GetDeletionTimestamp().IsZero() {
		return fmt.Errorf("ExternalSecret %s/%s: %w", obj.GetNamespace(), obj.GetName(), ErrExternalSecretTerminating)
	}

	policy, err := readOptionalStringField(obj, "spec", "refreshPolicy")
	if err != nil {
		return fmt.Errorf("ExternalSecret %s/%s: %w: %v", obj.GetNamespace(), obj.GetName(), ErrExternalSecretRefreshUnsupported, err)
	}

	switch policy {
	case "OnChange":
		return nil
	case "CreatedOnce":
		return fmt.Errorf("ExternalSecret %s/%s uses refreshPolicy=CreatedOnce: %w", obj.GetNamespace(), obj.GetName(), ErrExternalSecretRefreshUnsupported)
	case "", "Periodic":
		interval, err := readOptionalStringField(obj, "spec", "refreshInterval")
		if err != nil {
			return fmt.Errorf("ExternalSecret %s/%s: %w: %v", obj.GetNamespace(), obj.GetName(), ErrExternalSecretRefreshUnsupported, err)
		}
		if strings.TrimSpace(interval) == "" {
			// ESO defaults omitted refreshInterval to 1h under Periodic.
			return nil
		}
		d, err := time.ParseDuration(interval)
		if err != nil {
			return fmt.Errorf("ExternalSecret %s/%s has invalid refreshInterval %q: %w", obj.GetNamespace(), obj.GetName(), interval, ErrExternalSecretRefreshUnsupported)
		}
		if d <= 0 {
			// Under current ESO Periodic semantics, refreshInterval <= 0 disables
			// subsequent refreshes including annotation changes once synced.
			return fmt.Errorf("ExternalSecret %s/%s has refreshInterval=%q under Periodic policy: %w", obj.GetNamespace(), obj.GetName(), interval, ErrExternalSecretRefreshUnsupported)
		}
		return nil
	default:
		return fmt.Errorf("ExternalSecret %s/%s uses unsupported refreshPolicy %q: %w", obj.GetNamespace(), obj.GetName(), policy, ErrExternalSecretRefreshUnsupported)
	}
}

// RefreshExternalSecret patches only metadata.annotations["force-sync"] on a
// discovered external-secrets.io ExternalSecret using the caller's live client
// with UID and resourceVersion preconditions. It never reads target Secret data.
func RefreshExternalSecret(ctx context.Context, client dynamic.Interface, req ExternalSecretRefreshRequest) (ExternalSecretRefreshResult, error) {
	if client == nil {
		return ExternalSecretRefreshResult{}, errors.New("dynamic client not initialized")
	}
	if req.Namespace == "" || req.Name == "" {
		return ExternalSecretRefreshResult{}, errors.New("ExternalSecret namespace and name are required")
	}
	if err := validateExternalSecretGVR(req.GVR); err != nil {
		return ExternalSecretRefreshResult{}, err
	}

	resources := client.Resource(req.GVR).Namespace(req.Namespace)
	live, err := resources.Get(ctx, req.Name, metav1.GetOptions{})
	if err != nil {
		return ExternalSecretRefreshResult{}, err
	}
	if err := validateLiveExternalSecretIdentity(live, req); err != nil {
		return ExternalSecretRefreshResult{}, err
	}
	if err := CheckExternalSecretRefreshable(live); err != nil {
		return ExternalSecretRefreshResult{}, err
	}

	at := req.Now
	if at.IsZero() {
		at = time.Now()
	}
	previousMarker := live.GetAnnotations()[ExternalSecretForceSyncAnnotation]
	marker := nextForceSyncMarker(at.UTC(), previousMarker)

	body, err := json.Marshal(map[string]any{
		"metadata": map[string]any{
			"uid":             string(live.GetUID()),
			"resourceVersion": live.GetResourceVersion(),
			"annotations": map[string]any{
				ExternalSecretForceSyncAnnotation: marker,
			},
		},
	})
	if err != nil {
		return ExternalSecretRefreshResult{}, err
	}

	updated, err := resources.Patch(ctx, req.Name, types.MergePatchType, body, metav1.PatchOptions{})
	if err != nil {
		if workloadrestart.IsImmutableUID(err) {
			return ExternalSecretRefreshResult{}, fmt.Errorf("ExternalSecret %s/%s: %w: %w", req.Namespace, req.Name, ErrExternalSecretUIDMismatch, err)
		}
		return ExternalSecretRefreshResult{}, err
	}
	if updated == nil || updated.GetUID() != live.GetUID() {
		return ExternalSecretRefreshResult{}, fmt.Errorf("ExternalSecret %s/%s: %w", req.Namespace, req.Name, ErrExternalSecretUIDMismatch)
	}
	if updated.GetKind() != "ExternalSecret" || updated.GetNamespace() != req.Namespace || updated.GetName() != req.Name {
		return ExternalSecretRefreshResult{}, fmt.Errorf("ExternalSecret %s/%s: %w (returned unexpected resource identity)", req.Namespace, req.Name, ErrExternalSecretMarkerNotStored)
	}

	storedMarker := updated.GetAnnotations()[ExternalSecretForceSyncAnnotation]
	apiVersion := updated.GetAPIVersion()
	if apiVersion == "" {
		apiVersion = req.GVR.GroupVersion().String()
	}
	res := ExternalSecretRefreshResult{
		APIVersion:         apiVersion,
		Namespace:          updated.GetNamespace(),
		Name:               updated.GetName(),
		UID:                updated.GetUID(),
		ResourceVersion:    updated.GetResourceVersion(),
		ForceSyncMarker:    storedMarker,
		ObservedSyncStatus: readExternalSecretSyncStatus(updated),
	}
	if storedMarker != marker {
		return res, fmt.Errorf("ExternalSecret %s/%s: %w (expected %q, got %q)", req.Namespace, req.Name, ErrExternalSecretMarkerNotStored, marker, storedMarker)
	}
	res.PatchAdmitted = true
	return res, nil
}

func validateExternalSecretGVR(gvr schema.GroupVersionResource) error {
	if gvr.Group != ExternalSecretAPIGroup || gvr.Resource != ExternalSecretResource {
		return fmt.Errorf("%w: %s", ErrExternalSecretUnsupportedGVR, gvr.String())
	}
	switch gvr.Version {
	case "v1", "v1beta1":
		return nil
	default:
		return fmt.Errorf("%w: version %q is not supported", ErrExternalSecretUnsupportedGVR, gvr.Version)
	}
}

func validateLiveExternalSecretIdentity(obj *unstructured.Unstructured, req ExternalSecretRefreshRequest) error {
	expectedAPIVersion := req.GVR.GroupVersion().String()
	if obj == nil || obj.GetUID() == "" || obj.GetResourceVersion() == "" ||
		obj.GetKind() != "ExternalSecret" || obj.GetNamespace() != req.Namespace || obj.GetName() != req.Name ||
		(obj.GetAPIVersion() != "" && obj.GetAPIVersion() != expectedAPIVersion) {
		return fmt.Errorf("ExternalSecret %s/%s: Kubernetes returned a resource without the expected %s ExternalSecret identity", req.Namespace, req.Name, expectedAPIVersion)
	}
	if req.UID != "" && obj.GetUID() != req.UID {
		return fmt.Errorf("ExternalSecret %s/%s: %w (expected %s, got %s)", req.Namespace, req.Name, ErrExternalSecretUIDMismatch, req.UID, obj.GetUID())
	}
	if req.ResourceVersion != "" && obj.GetResourceVersion() != req.ResourceVersion {
		return apierrors.NewConflict(req.GVR.GroupResource(), req.Name,
			fmt.Errorf("resourceVersion changed from %s to %s", req.ResourceVersion, obj.GetResourceVersion()))
	}
	return nil
}

func nextForceSyncMarker(at time.Time, previous string) string {
	marker := strconv.FormatInt(at.Unix(), 10)
	if marker != previous {
		return marker
	}
	nano := strconv.FormatInt(at.UnixNano(), 10)
	if nano != previous {
		return nano
	}
	return strconv.FormatInt(at.UnixNano()+1, 10)
}

func readOptionalStringField(obj *unstructured.Unstructured, path ...string) (string, error) {
	v, found, err := unstructured.NestedFieldNoCopy(obj.Object, path...)
	if err != nil {
		return "", err
	}
	if !found || v == nil {
		return "", nil
	}
	s, ok := v.(string)
	if !ok {
		return "", fmt.Errorf("%s must be a string", strings.Join(path, "."))
	}
	return s, nil
}

func readExternalSecretSyncStatus(obj *unstructured.Unstructured) ExternalSecretSyncStatus {
	var out ExternalSecretSyncStatus
	if refreshTime, found, err := unstructured.NestedString(obj.Object, "status", "refreshTime"); err == nil && found {
		out.RefreshTime = refreshTime
	}
	if syncedRV, found, err := unstructured.NestedString(obj.Object, "status", "syncedResourceVersion"); err == nil && found {
		out.SyncedResourceVersion = syncedRV
	}
	if raw, found, err := unstructured.NestedSlice(obj.Object, "status", "conditions"); err == nil && found {
		for _, entry := range raw {
			cond, ok := entry.(map[string]any)
			if !ok {
				continue
			}
			if condType, _ := cond["type"].(string); condType != "Ready" {
				continue
			}
			out.Ready, _ = cond["status"].(string)
			out.Reason, _ = cond["reason"].(string)
			out.Message, _ = cond["message"].(string)
			break
		}
	}
	return out
}
