package k8score

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"strings"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const lastAppliedAnnotation = "kubectl.kubernetes.io/last-applied-configuration"

// HelmReleaseSecretType is the type Helm gives the Secrets that store
// releases, one Secret per revision.
const HelmReleaseSecretType corev1.SecretType = "helm.sh/release.v1"

// tlsKeyDigestThreshold is the minimum byte size at which a TLS Secret's
// tls.key value is replaced by a SHA-256 cache digest. Real RSA/ECDSA PEM
// private keys are 227-3,300+ bytes; tiny synthetic keys stay inline.
const tlsKeyDigestThreshold = 256

// DropManagedFields is a SharedInformer transform that reduces memory usage
// by removing managedFields and kubectl last-applied from cached objects.
// This is the union of transforms used by both Radar and skyhook-connector.
//
// It also:
//   - Replaces each value of a Helm release Secret (see IsHelmReleaseSecret)
//     and large tls.key values (>256B) in kubernetes.io/tls Secrets with a
//     SHA-256 digest. Keys stay so counts and change diffs are preserved;
//     anything serving a cached Secret must use WithoutHelmReleaseValues, and
//     single-object reads must fetch Secrets where HasDigestedSecretValues is
//     true live from the API server.
//   - Drops Node.Status.Images (often 30-100 cached container images per node),
//     which Radar never reads. Status.VolumesAttached and VolumesInUse stay.
//   - Trims heavy runtime-only PodSpec fields from scaled-to-zero
//     Deployment-owned ReplicaSets (see IsHistoricalReplicaSet), keeping
//     container names/images, ValueFrom env refs, EnvFrom, ConfigMap/Secret/
//     PVC/Projected volumes, ServiceAccountName, NodeName, and ImagePullSecrets.
//     Single-object reads fetch such ReplicaSets live from the API server.
func DropManagedFields(obj any) (any, error) {
	if meta, ok := obj.(metav1.Object); ok {
		meta.SetManagedFields(nil)
		// Drift and the GitOps write guard read last-applied with a direct
		// GET; nothing reads it from the cache.
		delete(meta.GetAnnotations(), lastAppliedAnnotation)
	}

	switch o := obj.(type) {
	case *corev1.Secret:
		digestSecretValuesInPlace(o)

	case *corev1.Node:
		o.Status.Images = nil

	case *appsv1.ReplicaSet:
		if IsHistoricalReplicaSet(o) {
			trimHistoricalPodSpec(&o.Spec.Template.Spec)
		}

	case *corev1.Event:
		// Special handling for Events — aggressively strip to essentials
		var evLabels map[string]string
		if len(o.Labels) > 0 {
			evLabels = maps.Clone(o.Labels)
		}
		return &corev1.Event{
			ObjectMeta: metav1.ObjectMeta{
				Name:              o.Name,
				Namespace:         o.Namespace,
				UID:               o.UID,
				ResourceVersion:   o.ResourceVersion,
				CreationTimestamp: o.CreationTimestamp,
				Labels:            evLabels,
			},
			InvolvedObject: o.InvolvedObject,
			Related:        o.Related,
			Reason:         o.Reason,
			Message:        o.Message,
			Type:           o.Type,
			Count:          o.Count,
			FirstTimestamp: o.FirstTimestamp,
			LastTimestamp:  o.LastTimestamp,
			// Events recorded through events.k8s.io carry their times here
			// instead of in First/LastTimestamp.
			EventTime: o.EventTime,
			Series:    o.Series,
		}, nil
	}

	return obj, nil
}

// IsHistoricalReplicaSet reports whether rs is a scaled-to-zero ReplicaSet
// owned by a Deployment. Rollout-owned ReplicaSets are intentionally excluded
// because upgrade scans inspect them directly.
func IsHistoricalReplicaSet(rs *appsv1.ReplicaSet) bool {
	if rs == nil || rs.Spec.Replicas == nil || *rs.Spec.Replicas != 0 || rs.Status.Replicas != 0 {
		return false
	}
	for _, ref := range rs.OwnerReferences {
		if ref.Kind == "Deployment" {
			return true
		}
	}
	return false
}

func trimHistoricalPodSpec(spec *corev1.PodSpec) {
	trimHistoricalContainers(spec.Containers)
	trimHistoricalContainers(spec.InitContainers)
	spec.EphemeralContainers = nil
	spec.Tolerations = nil
	spec.Affinity = nil
	spec.TopologySpreadConstraints = nil
	spec.SecurityContext = nil
	spec.DNSConfig = nil
	spec.HostAliases = nil
	spec.Overhead = nil
	spec.ReadinessGates = nil
	spec.NodeSelector = nil

	if len(spec.Volumes) > 0 {
		kept := spec.Volumes[:0]
		for _, v := range spec.Volumes {
			if v.ConfigMap != nil || v.Secret != nil || v.PersistentVolumeClaim != nil || v.Projected != nil {
				kept = append(kept, v)
			}
		}
		if len(kept) == 0 {
			spec.Volumes = nil
		} else {
			spec.Volumes = kept[:len(kept):len(kept)]
		}
	}
}

func trimHistoricalContainers(containers []corev1.Container) {
	for i := range containers {
		c := &containers[i]
		var keptEnv []corev1.EnvVar
		for _, e := range c.Env {
			if e.ValueFrom != nil {
				keptEnv = append(keptEnv, e)
			}
		}
		*c = corev1.Container{
			Name:    c.Name,
			Image:   c.Image,
			Env:     keptEnv,
			EnvFrom: c.EnvFrom,
		}
	}
}

func digestSecretValuesInPlace(secret *corev1.Secret) {
	if secret == nil || len(secret.Data) == 0 {
		return
	}
	if IsHelmReleaseSecret(secret) {
		for key, value := range secret.Data {
			// Watch-list informers run the transform twice on objects present
			// at startup, so a value may already be a digest.
			if !isHelmReleaseValueDigest(value) {
				secret.Data[key] = helmReleaseValueDigest(value)
			}
		}
		return
	}
	if secret.Type == corev1.SecretTypeTLS {
		if value, ok := secret.Data["tls.key"]; ok && len(value) > tlsKeyDigestThreshold && !isHelmReleaseValueDigest(value) {
			secret.Data["tls.key"] = helmReleaseValueDigest(value)
		}
	}
}

// HasDigestedSecretValues reports whether any key in secret.Data holds a cache
// digest in place of its raw value (Helm release Secrets and TLS Secrets with
// a digested tls.key). Single-object GETs must read such Secrets live from the
// API server.
func HasDigestedSecretValues(secret *corev1.Secret) bool {
	if secret == nil {
		return false
	}
	if IsHelmReleaseSecret(secret) {
		return true
	}
	for _, value := range secret.Data {
		if isHelmReleaseValueDigest(value) {
			return true
		}
	}
	return false
}

// IsHelmReleaseSecret reports whether secret is a Helm release Secret. The
// informer cache holds these with digests in place of their values (see
// DropManagedFields).
func IsHelmReleaseSecret(secret *corev1.Secret) bool {
	return secret != nil && secret.Type == HelmReleaseSecretType
}

// WithoutHelmReleaseValues returns secret as it may be served from the cache:
// any key replaced with a cache digest (Helm release values and digested TLS
// private keys) is blanked to nil while non-digested keys (such as tls.crt)
// remain intact. Secrets with no digested values are returned unchanged.
// Kept under its existing exported name for pkg/ compatibility.
func WithoutHelmReleaseValues(secret *corev1.Secret) *corev1.Secret {
	if !HasDigestedSecretValues(secret) || len(secret.Data) == 0 {
		return secret
	}
	out := *secret
	out.Data = make(map[string][]byte, len(secret.Data))
	isHelm := IsHelmReleaseSecret(secret)
	for key, value := range secret.Data {
		if isHelm || isHelmReleaseValueDigest(value) {
			out.Data[key] = nil
		} else {
			out.Data[key] = value
		}
	}
	return &out
}

const helmReleaseDigestPrefix = "radar-cache-digest:sha256:"

func helmReleaseValueDigest(value []byte) []byte {
	sum := sha256.Sum256(value)
	return []byte(helmReleaseDigestPrefix + hex.EncodeToString(sum[:]))
}

func isHelmReleaseValueDigest(value []byte) bool {
	return len(value) == len(helmReleaseDigestPrefix)+2*sha256.Size && bytes.HasPrefix(value, []byte(helmReleaseDigestPrefix))
}

// DropUnstructuredManagedFields is the dynamic-cache counterpart of
// DropManagedFields. It's the SharedInformer transform for dynamic
// informers — which carry *unstructured.Unstructured — and mirrors the
// typed-cache transform's intent: shrink cached objects before they hit
// the store.
//
// Mutates in-place. SharedInformer transforms run before the object becomes
// visible to cache readers (Watch-List informers can run the transform twice
// on startup objects, so all operations here must be idempotent). Do NOT call
// this from places that hand you an object off the cache — those need
// StripUnstructuredFields which deep-copies.
//
// Always strips:
//   - metadata.managedFields
//   - kubectl.kubernetes.io/last-applied-configuration. GitOps drift
//     detection needs this annotation, but it pulls live objects via a
//     dedicated direct-GET path (DynamicResourceCache.GetDirectPreserveLastApplied)
//     so the informer cache never has to retain it — which matters
//     because the dynamic cache can host core kinds (apps/Deployment,
//     /v1/Service, etc.) referenced from an Argo Application's
//     status.resources, where retaining last-applied across every object
//     cluster-wide would be a meaningful memory regression to power a
//     per-page diagnostic.
//
// DynamicResourceCache's informer transform also interns repeated map keys and
// short string values (<=256 bytes, excluding high-cardinality metadata/timestamp
// fields and Secret-bearing kinds' values) in place via per-cache bounded
// sharded tables. Direct callers of DropUnstructuredManagedFields skip
// interning so no process-wide table retains strings across contexts.
//
// For Longhorn Engines, also strips the status maps in
// longhornEngineUnreadStatus; for Longhorn Nodes, each disk's
// longhornDiskUnreadStatus maps.
//
// For Trivy SBOM reports, also strips the CycloneDX parts Radar never reads:
// each component's properties and bom-ref, and the dependency graph. They are
// about three quarters of a report, and on a cluster that runs Trivy the
// reports can be most of Radar's memory. Component name, version, purl, type
// and licenses stay for the list, search and AI context; the summary keeps the
// dependency count.
//
// For Trivy VulnerabilityReports and ClusterVulnerabilityReports, keeps only
// the per-vulnerability fields read by Radar's vulnerability engine, search,
// and UI table, stripping descriptions, links, CVSS maps, and target metadata.
//
// For PolicyReports / ClusterPolicyReports (wgpolicyk8s.io) and Reports /
// ClusterReports (openreports.io), strips results[].properties, timestamp,
// and scored, which are unused by the policy index, handlers, and UI cells.
//
// For Sveltos ClusterConfigurations, strips Helm repository URLs
// (DropSveltosRepoURLs), so search and change history never see them.
//
// For Argo Workflows, keeps only the parts of status that lists read: see
// trimWorkflowStatus. The steps it keeps are records that every transformed
// Workflow points at, so the result must not be modified.
//
// Every kind this strips beyond managedFields and last-applied must be listed
// by TransformOmitsFields, so a single-object read returns the whole object.
//
// For CustomResourceDefinitions specifically, also strips:
//   - spec.versions[].schema — the OpenAPI v3 schema. On operator-heavy
//     clusters a single CRD's schema is 50-100KB (ArgoCD, cert-manager,
//     Istio) and 100+ CRDs easily produce a multi-MB list response.
//     Radar doesn't render CRD schemas; a future "inspect CRD schema"
//     feature should fetch fresh from the API server.
//   - spec.conversion — webhook config. Not rendered.
//
// Explicitly preserves:
//   - spec.versions[].name and served/storage/deprecated flags
//   - spec.versions[].additionalPrinterColumns — drives column hints
//   - spec.group, spec.names, spec.scope, status.*
//
// longhornEngineUnreadStatus are the Engine status maps Radar never reads: one
// entry per snapshot, backup, restore, purge or clone, rewritten on each of
// them. Replica modes and addresses and rebuild progress stay.
var longhornEngineUnreadStatus = []string{"snapshots", "backupStatus", "restoreStatus", "purgeStatus", "cloneStatus", "replicaTransitionTimeMap"}

// longhornDiskUnreadStatus are the per-disk maps of a Longhorn Node with one
// entry per replica or backing image scheduled on the disk, so they grow with
// the cluster; Replica objects already say which disk each replica is on.
var longhornDiskUnreadStatus = []string{"scheduledReplica", "scheduledBackingImage"}

func DropUnstructuredManagedFields(obj any) (any, error) {
	return dropUnstructuredManagedFields(obj, nil, false)
}

func dropUnstructuredManagedFields(obj any, interners *unstructuredInterners, skipValues bool) (any, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok {
		// Dynamic informer should never hand us anything else, but be
		// defensive — return the object unchanged rather than erroring,
		// because a transform error is fatal for the informer.
		return obj, nil
	}

	unstructured.RemoveNestedField(u.Object, "metadata", "managedFields")
	unstructured.RemoveNestedField(u.Object, "metadata", "annotations", lastAppliedAnnotation)

	DropSveltosRepoURLs(u)

	if u.GetKind() == "Engine" && strings.HasPrefix(u.GetAPIVersion(), "longhorn.io/") {
		for _, field := range longhornEngineUnreadStatus {
			unstructured.RemoveNestedField(u.Object, "status", field)
		}
	}
	if u.GetKind() == "Node" && strings.HasPrefix(u.GetAPIVersion(), "longhorn.io/") {
		if disks, found, _ := unstructured.NestedFieldNoCopy(u.Object, "status", "diskStatus"); found {
			disks, _ := disks.(map[string]any)
			for _, disk := range disks {
				if d, ok := disk.(map[string]any); ok {
					for _, field := range longhornDiskUnreadStatus {
						delete(d, field)
					}
				}
			}
		}
	}

	if isTrivySBOMReport(u) {
		unstructured.RemoveNestedField(u.Object, "report", "components", "dependencies")
		components, _, _ := unstructured.NestedFieldNoCopy(u.Object, "report", "components", "components")
		list, _ := components.([]any)
		for _, c := range list {
			if m, ok := c.(map[string]any); ok {
				delete(m, "properties")
				delete(m, "bom-ref")
			}
		}
	}

	if isTrivyVulnerabilityReport(u) {
		vulns, _, _ := unstructured.NestedFieldNoCopy(u.Object, "report", "vulnerabilities")
		list, _ := vulns.([]any)
		for i, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			// Build a right-sized map containing only kept keys so Go doesn't
			// retain the larger pre-strip bucket table.
			compact := make(map[string]any, min(len(m), len(trivyVulnerabilityKeptKeys)))
			for _, key := range trivyVulnerabilityKeptKeys {
				if v, exists := m[key]; exists {
					compact[key] = v
				}
			}
			list[i] = compact
		}
	}

	if isPolicyReport(u) {
		results, _, _ := unstructured.NestedFieldNoCopy(u.Object, "results")
		list, _ := results.([]any)
		for i, item := range list {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			origLen := len(m)
			delete(m, "properties")
			delete(m, "timestamp")
			delete(m, "scored")
			// Go maps never shrink buckets on delete; re-pack when stripping
			// drops an entry across the 8-slot single-bucket threshold.
			if origLen > 8 && len(m) <= 8 {
				compact := make(map[string]any, len(m))
				for k, v := range m {
					compact[k] = v
				}
				list[i] = compact
			}
		}
	}

	var workflowStatus, workflowPods map[string]any
	if u.GetKind() == "Workflow" && strings.HasPrefix(u.GetAPIVersion(), "argoproj.io/") {
		if status, ok := u.Object["status"].(map[string]any); ok {
			workflowStatus, workflowPods = trimWorkflowStatus(status)
			u.Object["status"] = workflowStatus
		}
	}

	if u.GetKind() == "CustomResourceDefinition" {
		// Strip .schema from each version entry. Preserve everything
		// else (name, served, storage, deprecated, additionalPrinterColumns).
		if versions, found, _ := unstructured.NestedSlice(u.Object, "spec", "versions"); found {
			for i, v := range versions {
				vm, ok := v.(map[string]any)
				if !ok {
					continue
				}
				delete(vm, "schema")
				versions[i] = vm
			}
			// SetNestedSlice can only fail on non-serializable types; slices
			// of map[string]any are always fine. Ignoring the error is safe.
			_ = unstructured.SetNestedSlice(u.Object, versions, "spec", "versions")
		}

		// spec.conversion holds the webhook clientConfig (caBundle + URL)
		// for conversion webhooks. Not rendered by Radar.
		unstructured.RemoveNestedField(u.Object, "spec", "conversion")
	}

	interners.internObject(u.Object, !skipValues && !isSecretBearingUnstructuredKind(u.GetKind()))

	// Interning writes to the maps it visits, and these are shared.
	if workflowPods != nil {
		workflowStatus["nodes"] = workflowPods
	}

	return u, nil
}

// workflowStatusKept are the Workflow status fields the cache keeps as they
// are. Everything else in status is dropped: Argo adds fields between versions,
// some with an entry per step.
var workflowStatusKept = []string{"phase", "startedAt", "finishedAt", "progress", "message", "conditions"}

// workflowSteps are the cached records of steps that have nothing to say beyond
// their phase, one per phase. A finished Workflow can have hundreds of steps,
// and a map of its own for each would cost more than the rest of the Workflow.
// Every cached Workflow points at these, so they must never be written to.
var workflowSteps = func() map[string]map[string]any {
	steps := make(map[string]map[string]any)
	for _, phase := range []string{"Pending", "Running", "Succeeded", "Skipped", "Failed", "Error", "Omitted"} {
		steps[phase] = map[string]any{"type": "Pod", "phase": phase}
	}
	return steps
}()

// trimWorkflowStatus returns what the cache keeps of an Argo Workflow's status,
// where Argo records every step and a copy of the templates it ran. Those are
// most of a finished Workflow's size, and a single-object read still returns
// them. kept has the fields lists read. pods is what is kept of nodes: each
// Pod's type and phase, for progress and Pod counts, and for a Pod with a
// message, what search needs to find it. The caller sets pods as kept's nodes
// after interning.
func trimWorkflowStatus(status map[string]any) (kept, pods map[string]any) {
	kept = keepKeys(status, workflowStatusKept...)

	if nodes, ok := status["nodes"].(map[string]any); ok {
		pods = make(map[string]any)
		for id, raw := range nodes {
			node, _ := raw.(map[string]any)
			if node["type"] != "Pod" {
				continue
			}
			phase, _ := node["phase"].(string)
			message, _ := node["message"].(string)
			if step, ok := workflowSteps[phase]; ok && message == "" {
				pods[id] = step
			} else {
				pods[id] = keepKeys(node, "type", "phase", "message", "displayName", "templateName", "hostNodeName")
			}
		}
	}

	// The Applications view shows the image of a Workflow run from a template.
	if stored, ok := status["storedWorkflowTemplateSpec"].(map[string]any); ok {
		templates, _ := stored["templates"].([]any)
		var images []any
		for _, raw := range templates {
			template, _ := raw.(map[string]any)
			container, _ := template["container"].(map[string]any)
			if image, _ := container["image"].(string); image != "" {
				images = append(images, map[string]any{"container": map[string]any{"image": image}})
			}
		}
		if images != nil {
			kept["storedWorkflowTemplateSpec"] = map[string]any{"templates": images}
		}
	}
	return kept, pods
}

// keepKeys returns a new map with only keys of m. Deleting from m instead
// would leave its full-size table allocated.
func keepKeys(m map[string]any, keys ...string) map[string]any {
	out := make(map[string]any, len(keys))
	for _, key := range keys {
		if v, ok := m[key]; ok {
			out[key] = v
		}
	}
	return out
}

func isTrivySBOMReport(u *unstructured.Unstructured) bool {
	kind := u.GetKind()
	return (kind == "SbomReport" || kind == "ClusterSbomReport") && strings.HasPrefix(u.GetAPIVersion(), trivyGroup+"/")
}

func isTrivyVulnerabilityReport(u *unstructured.Unstructured) bool {
	kind := u.GetKind()
	return (kind == "VulnerabilityReport" || kind == "ClusterVulnerabilityReport") && strings.HasPrefix(u.GetAPIVersion(), trivyGroup+"/")
}

func isPolicyReport(u *unstructured.Unstructured) bool {
	kind := u.GetKind()
	av := u.GetAPIVersion()
	return ((kind == "PolicyReport" || kind == "ClusterPolicyReport") && strings.HasPrefix(av, "wgpolicyk8s.io/")) ||
		((kind == "Report" || kind == "ClusterReport") && strings.HasPrefix(av, "openreports.io/"))
}

// trivyVulnerabilityKeptKeys are the vulnerability entry keys kept in cache.
// Today's cache-backed readers use:
//   - internal/vulnerabilities/engine.go (parseFindings)
//   - internal/search/trivy.go
//   - packages/k8s-ui/src/components/resources/resource-utils-trivy.ts
//
// cvsssource is kept alongside score because score is vendor-specific.
//
// Warning: any future cache-backed reader (list, index, search, rollup) that
// reads another vulnerability field must add its key here. Detail views fetch
// live from the API server (TransformOmitsFields), so an omitted key silently
// reads empty in cache-backed paths while still appearing in detail views.
var trivyVulnerabilityKeptKeys = [...]string{
	"vulnerabilityID",
	"severity",
	"resource",
	"installedVersion",
	"fixedVersion",
	"title",
	"primaryLink",
	"packageType",
	"packagePURL",
	"publishedDate",
	"lastModifiedDate",
	"score",
	"cvsssource",
}

const trivyGroup = "aquasecurity.github.io"

// TransformOmitsFields reports whether DropUnstructuredManagedFields removes
// fields of gvr's objects beyond managedFields and last-applied. Reads of one
// such object go to the API server, so the detail view, YAML and MCP
// get_resource see it whole; lists and search keep using the cache.
func TransformOmitsFields(gvr schema.GroupVersionResource) bool {
	switch {
	case gvr.Group == "apiextensions.k8s.io" && gvr.Resource == "customresourcedefinitions":
		return true
	case gvr.Group == trivyGroup && (gvr.Resource == "sbomreports" || gvr.Resource == "clustersbomreports" || gvr.Resource == "vulnerabilityreports" || gvr.Resource == "clustervulnerabilityreports"):
		return true
	case gvr.Group == "wgpolicyk8s.io" && (gvr.Resource == "policyreports" || gvr.Resource == "clusterpolicyreports"):
		return true
	case gvr.Group == "openreports.io" && (gvr.Resource == "reports" || gvr.Resource == "clusterreports"):
		return true
	case gvr.Group == "longhorn.io" && (gvr.Resource == "engines" || gvr.Resource == "nodes"):
		return true
	case gvr.Group == "config.projectsveltos.io" && gvr.Resource == "clusterconfigurations":
		// Direct reads strip the same field. They must stay direct anyway: the
		// chart grants Radar only get, so an informer could never fill.
		return true
	case isArgoWorkflows(gvr):
		return true
	}
	return false
}

func isArgoWorkflows(gvr schema.GroupVersionResource) bool {
	return gvr.Group == "argoproj.io" && gvr.Resource == "workflows"
}

// HideAttachmentMetadata replaces the values of a VolumeAttachment's
// status.attachmentMetadata in place and keeps their names. Drivers may return
// anything there, and some return a connection password.
func HideAttachmentMetadata(u *unstructured.Unstructured) {
	if u.GetKind() != "VolumeAttachment" || !strings.HasPrefix(u.GetAPIVersion(), "storage.k8s.io/") {
		return
	}
	metadata, _, _ := unstructured.NestedFieldNoCopy(u.Object, "status", "attachmentMetadata")
	values, _ := metadata.(map[string]any)
	for name := range values {
		values[name] = "[REDACTED]"
	}
}

// DropSveltosRepoURLs removes the Helm repository URLs a ClusterConfiguration
// records for each release, in place. Sveltos copies them from the profile, so
// they may embed a user and password.
func DropSveltosRepoURLs(u *unstructured.Unstructured) {
	if u.GetKind() != "ClusterConfiguration" || !strings.HasPrefix(u.GetAPIVersion(), "config.projectsveltos.io/") {
		return
	}
	for _, field := range []string{"clusterProfileResources", "profileResources"} {
		value, _, _ := unstructured.NestedFieldNoCopy(u.Object, "status", field)
		profiles, _ := value.([]any)
		for _, profile := range profiles {
			owner, _ := profile.(map[string]any)
			features, _ := owner["Features"].([]any)
			for _, item := range features {
				feature, _ := item.(map[string]any)
				charts, _ := feature["charts"].([]any)
				for _, chart := range charts {
					release, _ := chart.(map[string]any)
					delete(release, "repoURL")
				}
			}
		}
	}
}

// StripUnstructuredFields removes managedFields and heavy internal annotations
// from a deep copy of an unstructured object, so outward readers never leak a
// full desired manifest through last-applied. The informer transform already
// drops it from cached objects; GitOps drift reads it through
// GetDirectPreserveLastApplied instead.
func StripUnstructuredFields(u *unstructured.Unstructured) *unstructured.Unstructured {
	return stripUnstructuredFields(u, false)
}

// StripUnstructuredFieldsPreserveLastApplied removes managedFields from a deep
// copy while preserving kubectl last-applied. Use only for internal drift
// computation paths; API/UI/MCP payloads should call StripUnstructuredFields.
func StripUnstructuredFieldsPreserveLastApplied(u *unstructured.Unstructured) *unstructured.Unstructured {
	return stripUnstructuredFields(u, true)
}

func stripUnstructuredFields(u *unstructured.Unstructured, preserveLastApplied bool) *unstructured.Unstructured {
	if u == nil {
		return nil
	}

	cp := u.DeepCopy()
	unstructured.RemoveNestedField(cp.Object, "metadata", "managedFields")
	if !preserveLastApplied {
		DropSveltosRepoURLs(cp)
		if annotations := cp.GetAnnotations(); annotations != nil {
			delete(annotations, lastAppliedAnnotation)
			if len(annotations) == 0 {
				cp.SetAnnotations(nil)
			} else {
				cp.SetAnnotations(annotations)
			}
		}
	}
	return cp
}
