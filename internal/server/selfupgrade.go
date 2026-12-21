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

	"github.com/Masterminds/semver/v3"
	"helm.sh/helm/v3/pkg/releaseutil"
	"helm.sh/helm/v3/pkg/storage/driver"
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
	"github.com/skyhook-io/radar/pkg/readreason"
)

// selfUpgradeDisabledCode is the error_code of the refusal under
// --disable-self-upgrade.
const selfUpgradeDisabledCode = "self_upgrade_disabled"

// selfUpgradeVersionCode is the error_code of a refusal for the requested
// version: older than the running one, a pre-release without
// --self-upgrade-allow-prerelease, or a running version Radar can't read.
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
	if msg, blocked := k8s.SelfUpgradeBlocked(); blocked {
		s.writeErrorCode(w, http.StatusServiceUnavailable, selfUpgradeDisabledCode, msg)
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
	// The version rules are local: Radar Cloud picks the target, but can't
	// relax them.
	switch decision, msg := selfUpgradeVersionDecision(version.Current, tag, k8s.SelfUpgradeAllowPrerelease); decision {
	case upgradeSameVersion:
		s.writeJSON(w, map[string]string{"status": "already running", "message": msg})
		return
	case upgradeRefused:
		log.Printf("[self-upgrade] refused: running=%s target=%s", logsafe.Sanitize(version.Current), logsafe.Sanitize(tag))
		s.writeErrorCode(w, http.StatusConflict, selfUpgradeVersionCode, msg)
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
	releaseName := deploy.Annotations["meta.helm.sh/release-name"]
	if releaseName == "" {
		releaseName = deployment
	}
	targetImage, err := selfUpgradeImage(deploy.Spec.Template.Spec.Containers, tag)
	if err != nil {
		log.Printf("[self-upgrade] resolve current Radar image failed: ns=%s deploy=%s tag=%s err=%v", ns, deployment, logsafe.Sanitize(tag), err)
		s.writeError(w, http.StatusServiceUnavailable, "current Radar image is not available")
		return
	}

	patch, err := selfUpgradeApplyPatch(r.Context(), ns, releaseName, deployment, targetImage)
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
		case isSelfUpgradeImagePolicyRefusal(err):
			s.writeError(w, http.StatusConflict, selfUpgradeDriftMessage)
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

type upgradeDecision int

const (
	upgradeAllowed upgradeDecision = iota
	upgradeSameVersion
	upgradeRefused
)

// selfUpgradeVersionDecision applies the version rules to an upgrade from
// running to target, both image tags. A newer stable release is allowed. The
// running version is a no-op. An older one is refused: going back is a
// rollback, for whoever manages the Helm release. A pre-release or a tag that
// isn't a version (a development build) is refused unless allowPrerelease,
// and even then can't be older than the running version. When Radar can't
// read its own version it refuses everything, since it can't tell newer from
// older.
func selfUpgradeVersionDecision(running, target string, allowPrerelease bool) (upgradeDecision, string) {
	runningVersion, err := semver.StrictNewVersion(strings.TrimPrefix(running, "v"))
	if err != nil {
		return upgradeRefused, fmt.Sprintf("Radar can't tell which version it runs (%q), so it won't upgrade itself. Upgrade Radar with Helm.", running)
	}
	targetVersion, err := semver.StrictNewVersion(strings.TrimPrefix(target, "v"))
	if err != nil {
		if !allowPrerelease {
			return upgradeRefused, fmt.Sprintf("%q isn't a Radar release, so Radar won't upgrade to it from Radar Cloud. To allow development builds, set selfUpgradeAllowPrerelease=true in Radar's Helm values.", target)
		}
		return upgradeAllowed, ""
	}
	switch cmp := targetVersion.Compare(runningVersion); {
	case cmp == 0:
		return upgradeSameVersion, fmt.Sprintf("Radar already runs %s.", runningVersion)
	case cmp < 0:
		return upgradeRefused, fmt.Sprintf("Radar runs %s, and %s is older. Radar Cloud only upgrades to a newer version. To go back, use helm rollback or helm upgrade with the version you want.", runningVersion, targetVersion)
	}
	if targetVersion.Prerelease() != "" && !allowPrerelease {
		return upgradeRefused, fmt.Sprintf("%s is a pre-release, so Radar won't upgrade to it from Radar Cloud. To allow pre-releases, set selfUpgradeAllowPrerelease=true in Radar's Helm values.", targetVersion)
	}
	return upgradeAllowed, ""
}

func isValidRadarImageTag(tag string) bool {
	return radarImageTagPattern.MatchString(tag)
}

// selfUpgradeImage keeps the repository already configured on the live Radar
// container and changes only its tag. Hub still supplies an allowlisted Radar
// tag, but installations using a private mirror must not be silently switched
// back to GHCR by the convenience action.
func selfUpgradeImage(containers []corev1.Container, tag string) (string, error) {
	for _, container := range containers {
		if container.Name != "radar" {
			continue
		}
		repository := imageutil.Repository(container.Image)
		if repository == "" {
			return "", errors.New("Radar container image repository is empty")
		}
		return repository + ":" + tag, nil
	}
	return "", errors.New("Radar container not found")
}

// selfUpgradeDriftMessage answers a refusal by the image-only admission
// policy. The apply re-sends the Deployment as Helm last installed it, so a
// field someone changed by hand since would be reverted, which that policy
// refuses. Radar Cloud cuts it at 200 characters.
const selfUpgradeDriftMessage = "Radar can't upgrade itself because its Deployment was changed outside Helm, for example its memory limit. " +
	"Put that change in your Helm values, then run helm upgrade."

// isSelfUpgradeImagePolicyRefusal reports whether the apply was refused by the
// chart's image-only policy. A policy refusal without a reason comes back as
// Invalid, naming the policy in its message.
func isSelfUpgradeImagePolicyRefusal(err error) bool {
	return apierrors.IsInvalid(err) &&
		strings.Contains(err.Error(), "ValidatingAdmissionPolicy") &&
		strings.Contains(err.Error(), k8s.SelfUpgradeImagePolicySuffix+"'")
}

// selfUpgradeReleaseReadMessage explains a failure to build the apply body
// from Radar's Helm release. Radar Cloud shows this text to the owner who
// clicked Upgrade and cuts it at 200 characters, so each stays shorter.
func selfUpgradeReleaseReadMessage(err error) string {
	switch {
	case errors.Is(err, driver.ErrReleaseNotFound):
		// Argo CD and helm template install the chart without a Helm release.
		return "Radar can't upgrade itself because it can't find its Helm release, which happens when it was installed with Argo CD or helm template. " +
			"Change the chart version where you manage Radar instead."
	case apierrors.IsForbidden(err):
		return "Radar can't upgrade itself because it isn't allowed to read its Helm release, a Secret in its own namespace. " +
			"Use helm upgrade, or let Radar's ServiceAccount get and list Secrets there."
	default:
		return "Radar can't upgrade itself, because it couldn't use the Helm release it was installed from. Upgrade Radar with helm upgrade."
	}
}

func selfUpgradeApplyPatch(ctx context.Context, namespace, releaseName, deployment, image string) ([]byte, error) {
	helmClient := helm.GetClient(ctx)
	if helmClient == nil {
		return nil, fmt.Errorf("helm client not initialized")
	}

	manifest, err := helmClient.GetManifest(namespace, releaseName, 0)
	if err != nil {
		return nil, fmt.Errorf("get release manifest: %w", err)
	}

	return buildSelfUpgradeApplyPatch(manifest, namespace, releaseName, deployment, image)
}

func buildSelfUpgradeApplyPatch(manifest, namespace, releaseName, deployment, image string) ([]byte, error) {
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
