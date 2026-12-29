package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"regexp"
	"strings"

	"helm.sh/helm/v3/pkg/chartutil"
	"helm.sh/helm/v3/pkg/releaseutil"
	"helm.sh/helm/v3/pkg/storage/driver"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/yaml"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/imageutil"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/logsafe"
	"github.com/skyhook-io/radar/internal/version"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/readreason"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// selfUpgradeDisabledCode is the error_code of the refusal under
// --disable-self-upgrade.
const selfUpgradeDisabledCode = "self_upgrade_disabled"

const selfUpgradeVersionCode = "self_upgrade_version_refused"

var radarImageTagPattern = regexp.MustCompile(`^[A-Za-z0-9_][A-Za-z0-9_.-]{0,63}$`)

// selfUpgradePatchOptions returns the PatchOptions used by the self-upgrade
// endpoint. The patch is Server-Side Apply using Helm's field manager and the
// full Deployment manifest from the Helm release, not a tiny image-only object.
// SSA treats each apply as the manager's full desired field set, so applying
// only `.image` would make Helm drop ownership of selector/template fields and
// fail on immutable-field validation. Force reclaims `.image` from stale
// strategic-merge self-upgrades that recorded ownership as (helm, Update).
//
// Extracted for tripwire test; if a refactor reverts these values, the
// test in selfupgrade_test.go fails before the bug ships.
func selfUpgradePatchOptions() metav1.PatchOptions {
	force := true
	return metav1.PatchOptions{FieldManager: "helm", Force: &force}
}

// SelfUpgradeRelease checks the live Deployment both when advertising an
// upgrade and when executing it. Flux can own a real Helm release, and a
// same-named release left over from a previous install proves nothing.
func SelfUpgradeRelease(deploy *appsv1.Deployment) (string, error) {
	ref := resourceid.NewRef("apps", "Deployment", deploy.Namespace, deploy.Name)
	var release resourceid.Ref
	for _, claim := range gitops.Claims(ref, deploy.Labels, deploy.Annotations) {
		if claim.Copied {
			continue
		}
		if claim.Source == gitops.ClaimSveltosProfile {
			return "", errors.New("Radar's Deployment names a Sveltos profile. Update Radar through that profile on the management cluster.")
		}
		if claim.Source != gitops.ClaimHelmRelease {
			return "", errors.New("Radar's Deployment has Argo CD or Flux tracking metadata. Update the version in Git and sync or reconcile the installation.")
		}
		release = claim.Manager
	}
	if release.Namespace != deploy.Namespace || chartutil.ValidateReleaseName(release.Name) != nil {
		return "", errors.New("Radar couldn't identify a Helm release for this Deployment in its namespace. Update the version where you manage Radar.")
	}
	return release.Name, nil
}

// handleSelfUpgrade patches this Radar Deployment's container image so the
// pod restarts on a new version. Called by Radar Cloud's upgrade-agent endpoint
// over the yamux tunnel — no user terminal or cloud credentials needed.
//
// Security: Cloud callers must be explicitly attributed organization owners,
// and Hub's requested target must be an allowlisted Radar tag. The live Radar
// container's repository is preserved so private mirrors are never silently
// replaced with GHCR. The apply body is the Helm release's rendered Deployment
// with only that image swapped, so the SA must also be able to read Helm release
// storage and patch its own Deployment (Helm rbac.selfUpgrade: true).
// MY_POD_NAMESPACE and MY_DEPLOYMENT_NAME must be set by the chart (downward API
// + static template value respectively) or the endpoint returns 503.
func (s *Server) handleSelfUpgrade(w http.ResponseWriter, r *http.Request) {
	// This endpoint exists only for Hub's tunnel control path, unlike the
	// generic settings gates that deliberately let non-Cloud OSS requests use
	// Kubernetes RBAC alone. Missing or unknown Cloud role attribution must
	// therefore fail closed.
	role := auth.CloudRoleFromContext(r.Context())
	if role != auth.RoleOwner {
		log.Printf("[self-upgrade] Cloud role %q denied agent upgrade: %q", role, r.URL.Path)
		s.writeErrorCode(w, http.StatusForbidden, auth.ErrCodeCloudRoleInsufficient,
			"Your Radar Cloud role ("+role.String()+") cannot upgrade the Radar agent. Requires owner.")
		return
	}

	// The operator's switch wins over RBAC: refuse even when Radar's
	// ServiceAccount could patch its own Deployment.
	if k8s.ForceDisableSelfUpgrade {
		s.writeErrorCode(w, http.StatusServiceUnavailable, selfUpgradeDisabledCode,
			"Self-upgrade is turned off on this cluster (disableSelfUpgrade). Upgrade Radar with Helm.")
		return
	}

	// The apply body comes from the Helm release manifest, which Helm keeps
	// in Secrets that Radar may not read under --secret-access=none.
	if k8s.ForceDisableSecretCollection {
		s.writeErrorCode(w, readStatusFor(readreason.RadarKindNotCollected), string(readreason.RadarKindNotCollected),
			"Radar can't upgrade itself on this cluster, because the upgrade reads Radar's Helm release from Secrets. "+k8s.SecretCollectionDisabledMessage+". Upgrade Radar with helm upgrade instead.")
		return
	}

	// Identity ships on every install (read-only self-description needs it), so
	// its presence no longer implies self-upgrade RBAC. Deliberately NOT gated
	// on a chart-set marker env: Hub's self-upgrade patches only the container
	// image, so a cluster that upgrades this way keeps its old pod template —
	// a new env requirement would permanently 503 the very mechanism that
	// delivered the binary. Authorization is left to the apiserver, whose
	// Forbidden on the Get below is translated into the same guidance.
	ns := os.Getenv("MY_POD_NAMESPACE")
	deployment := os.Getenv("MY_DEPLOYMENT_NAME")
	if ns == "" || deployment == "" {
		s.writeError(w, http.StatusServiceUnavailable,
			"self-upgrade not configured (set rbac.selfUpgrade=true in Helm values)")
		return
	}

	var req struct {
		Image string `json:"image"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		s.writeError(w, http.StatusBadRequest, "invalid request body")
		return
	}

	const allowedRepo = "ghcr.io/skyhook-io/radar:"
	if !strings.HasPrefix(req.Image, allowedRepo) {
		s.writeError(w, http.StatusBadRequest, "image must be from ghcr.io/skyhook-io/radar")
		return
	}
	tag := strings.TrimPrefix(req.Image, allowedRepo)
	if !isValidRadarImageTag(tag) {
		s.writeError(w, http.StatusBadRequest, "invalid image tag")
		return
	}
	same, err := version.CheckSelfUpgrade(version.Current, tag)
	if err != nil {
		s.writeErrorCode(w, http.StatusConflict, selfUpgradeVersionCode, err.Error())
		return
	}

	// Use the SA's ambient client, not the impersonated user client.
	// The SA has patch rights on its own Deployment; a hub-forwarded user
	// identity is a Cloud user ID, not a K8s principal, so impersonation
	// would fail anyway.
	r = r.WithContext(k8s.CaptureConnection(r.Context()))
	client := k8s.ConnectionFrom(r.Context()).Client()
	if client == nil {
		s.writeError(w, http.StatusServiceUnavailable, "k8s client not available")
		return
	}

	deploy, err := client.AppsV1().Deployments(ns).Get(r.Context(), deployment, metav1.GetOptions{})
	if err != nil {
		switch {
		case apierrors.IsNotFound(err):
			s.writeError(w, http.StatusNotFound, "deployment not found")
		case apierrors.IsForbidden(err):
			s.writeError(w, http.StatusForbidden, "SA lacks get permission on this Deployment (rbac.selfUpgrade=true?)")
		default:
			log.Printf("[self-upgrade] get deployment failed: ns=%s deploy=%s tag=%s err=%v", ns, deployment, logsafe.Sanitize(tag), err)
			s.writeError(w, http.StatusInternalServerError, "deployment lookup failed")
		}
		return
	}
	targetImage, desiredImage, err := selfUpgradeImage(deploy.Spec.Template.Spec.Containers, tag)
	if err != nil {
		log.Printf("[self-upgrade] resolve current Radar image failed: ns=%s deploy=%s tag=%s err=%v", ns, deployment, logsafe.Sanitize(tag), err)
		s.writeError(w, http.StatusServiceUnavailable, "current Radar image is not available")
		return
	}

	// An older Pod can still answer while its replacement rolls out.
	desiredTag := imageutil.ImageTag(desiredImage)
	if version.CanSelfUpgradeFrom(desiredTag) {
		targeted, err := version.CheckSelfUpgrade(desiredTag, tag)
		if err != nil {
			s.writeErrorCode(w, http.StatusConflict, selfUpgradeVersionCode, "Deployment already targets "+desiredTag+". "+err.Error())
			return
		}
		if targeted && !same {
			s.writeJSON(w, map[string]string{"status": "already targeted", "image": desiredImage})
			return
		}
		if same && !targeted {
			s.writeErrorCode(w, http.StatusConflict, selfUpgradeVersionCode, "Radar is running the requested version but its Deployment targets a different image. Check the rollout or use Helm.")
			return
		}
	} else {
		// A digest or mirror alias has no version to compare. Only trust the
		// running binary once all replicas have rolled over to that image.
		st := deploy.Status
		if st.ObservedGeneration < deploy.Generation || int(st.UpdatedReplicas) != appDesiredReplicas(deploy.Spec.Replicas) ||
			st.Replicas != st.UpdatedReplicas || st.AvailableReplicas != st.UpdatedReplicas {
			s.writeErrorCode(w, http.StatusConflict, selfUpgradeVersionCode, "Radar can't compare the image being rolled out. Wait for the rollout to finish or use Helm.")
			return
		}
	}
	if same {
		s.writeJSON(w, map[string]string{"status": "already running", "message": "Radar already runs " + tag + "."})
		return
	}

	releaseName, err := SelfUpgradeRelease(deploy)
	if err != nil {
		s.writeError(w, http.StatusServiceUnavailable, err.Error())
		return
	}
	patch, err := selfUpgradeApplyPatch(r.Context(), ns, releaseName, deployment, targetImage, deploy.ResourceVersion)
	if err != nil {
		log.Printf("[self-upgrade] failed to build apply patch: ns=%s deploy=%s tag=%s err=%v", ns, deployment, logsafe.Sanitize(tag), err)
		s.writeError(w, http.StatusServiceUnavailable, selfUpgradeReleaseReadMessage(err))
		return
	}

	_, err = client.AppsV1().Deployments(ns).Patch(
		r.Context(),
		deployment,
		types.ApplyPatchType,
		patch,
		selfUpgradePatchOptions(),
	)
	if err != nil {
		switch {
		case apierrors.IsNotFound(err):
			s.writeError(w, http.StatusNotFound, "deployment not found")
		case apierrors.IsForbidden(err):
			s.writeError(w, http.StatusForbidden, "SA lacks patch permission on this Deployment (rbac.selfUpgrade=true?)")
		case apierrors.IsConflict(err):
			// Force=true handles field-manager conflicts. A remaining
			// conflict here means a concurrent write raced this apply.
			s.writeError(w, http.StatusConflict, "concurrent modification, retry")
		case apierrors.IsTooManyRequests(err) || apierrors.IsServerTimeout(err):
			s.writeError(w, http.StatusServiceUnavailable, "apiserver throttled, retry")
		case apierrors.IsInvalid(err):
			s.writeError(w, http.StatusBadRequest, "invalid patch")
		default:
			log.Printf("[self-upgrade] patch failed: ns=%s deploy=%s tag=%s err=%v", ns, deployment, logsafe.Sanitize(tag), err)
			s.writeError(w, http.StatusInternalServerError, "patch failed")
		}
		return
	}

	log.Printf("[self-upgrade] initiated: ns=%s deploy=%s tag=%s", ns, deployment, logsafe.Sanitize(tag))
	s.writeJSON(w, map[string]string{"status": "upgrade initiated", "image": targetImage})
}

func isValidRadarImageTag(tag string) bool {
	return radarImageTagPattern.MatchString(tag)
}

// selfUpgradeImage keeps the repository already configured on the live Radar
// container and changes only its tag. Hub still supplies an allowlisted Radar
// tag, but installations using a private mirror must not be silently switched
// back to GHCR by the convenience action.
func selfUpgradeImage(containers []corev1.Container, tag string) (targetImage, desiredImage string, err error) {
	for _, container := range containers {
		if container.Name != "radar" {
			continue
		}
		repository := imageutil.Repository(container.Image)
		if repository == "" {
			return "", "", errors.New("Radar container image repository is empty")
		}
		return repository + ":" + tag, container.Image, nil
	}
	return "", "", errors.New("Radar container not found")
}

// Hub truncates the agent's explanation at 200 characters.
func selfUpgradeReleaseReadMessage(err error) string {
	switch {
	case errors.Is(err, driver.ErrReleaseNotFound):
		return "Radar couldn't find its Helm release. For Argo CD or helm template, update the chart in your deployment configuration. For Helm, check the release name and namespace."
	case apierrors.IsForbidden(err):
		return "Kubernetes denied access while Radar was reading its Helm release. Check whether Radar's ServiceAccount can list Secrets in its namespace, or use helm upgrade."
	default:
		return "Radar couldn't use its Helm release manifest. Check Radar's logs or upgrade through Helm or GitOps."
	}
}

func selfUpgradeApplyPatch(ctx context.Context, namespace, releaseName, deployment, image, resourceVersion string) ([]byte, error) {
	helmClient := helm.GetClient(ctx)
	if helmClient == nil {
		return nil, fmt.Errorf("helm client not initialized")
	}

	manifest, err := helmClient.GetManifest(namespace, releaseName, 0)
	if err != nil {
		return nil, fmt.Errorf("get release manifest: %w", err)
	}

	return buildSelfUpgradeApplyPatch(manifest, namespace, releaseName, deployment, image, resourceVersion)
}

func buildSelfUpgradeApplyPatch(manifest, namespace, releaseName, deployment, image, resourceVersion string) ([]byte, error) {
	for _, doc := range releaseutil.SplitManifests(manifest) {
		var obj map[string]any
		if err := yaml.Unmarshal([]byte(doc), &obj); err != nil {
			return nil, fmt.Errorf("parse manifest document: %w", err)
		}
		if len(obj) == 0 || obj["apiVersion"] != "apps/v1" || obj["kind"] != "Deployment" {
			continue
		}

		metadata, ok := obj["metadata"].(map[string]any)
		if !ok || metadata["name"] != deployment {
			continue
		}
		if manifestNamespace, ok := metadata["namespace"].(string); ok && manifestNamespace != "" && manifestNamespace != namespace {
			continue
		}

		if err := setContainerImage(obj, "radar", image); err != nil {
			return nil, err
		}

		// Force resolves field ownership, but a concurrent rollout must
		// invalidate the version decision made from the live Deployment.
		metadata["resourceVersion"] = resourceVersion
		metadata["namespace"] = namespace
		annotations, ok := metadata["annotations"].(map[string]any)
		if !ok {
			annotations = map[string]any{}
			metadata["annotations"] = annotations
		}
		annotations["meta.helm.sh/release-name"] = releaseName
		annotations["meta.helm.sh/release-namespace"] = namespace
		return json.Marshal(obj)
	}

	return nil, fmt.Errorf("deployment %s/%s not found in helm manifest", namespace, deployment)
}

func setContainerImage(obj map[string]any, containerName, image string) error {
	containers, ok, err := nestedSlice(obj, "spec", "template", "spec", "containers")
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("deployment manifest has no containers")
	}

	for _, item := range containers {
		container, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("deployment manifest contains a non-object container")
		}
		if container["name"] == containerName {
			container["image"] = image
			return nil
		}
	}

	return fmt.Errorf("container %q not found in deployment manifest", containerName)
}

func nestedSlice(obj map[string]any, fields ...string) ([]any, bool, error) {
	var current any = obj
	for _, field := range fields {
		currentMap, ok := current.(map[string]any)
		if !ok {
			return nil, false, fmt.Errorf("manifest path %q is not an object", field)
		}
		current, ok = currentMap[field]
		if !ok {
			return nil, false, nil
		}
	}

	items, ok := current.([]any)
	if !ok {
		return nil, false, fmt.Errorf("manifest path %q is not a list", strings.Join(fields, "."))
	}
	return items, true, nil
}
