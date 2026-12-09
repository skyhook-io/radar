package sveltos

import (
	"cmp"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
)

var managerEvidenceRank = map[ManagerEvidence]int{
	EvidenceProvisioned: 0,
	EvidenceManaging:    1,
	EvidenceFailed:      2,
	EvidenceRemoving:    3,
	EvidencePaused:      4,
	EvidenceDryRun:      5,
	EvidenceConflict:    6,
}

type profileIdentityKey struct {
	kind      string
	namespace string
	name      string
}

// FindManagers evaluates reverse-lookup management evidence for either a spoke
// Helm release (in.Helm == true) or a Sveltos-annotated Kubernetes object
// against one management cluster's ClusterSummaries and profiles. Every match
// requires an exact ownerReference UID join against a supplied profile.
// Always returns a non-nil slice sorted by evidence rank (winning manager
// before conflicting claimant).
func FindManagers(in ManagersInput) []ManagerMatch {
	matches, _ := EvaluateManagers(in)
	return matches
}

// EvaluateManagers evaluates reverse-lookup management evidence and reports
// whether any candidate match was withheld because its target registration
// could not be verified or the ClusterSummary predates the live registration.
func EvaluateManagers(in ManagersInput) ([]ManagerMatch, bool) {
	matches := []ManagerMatch{}
	if len(in.Targets) == 0 || len(in.Summaries) == 0 {
		return matches, false
	}

	targetSet := make(map[TargetKey]bool, len(in.Targets))
	for _, t := range in.Targets {
		targetSet[normalizeTargetKey(t)] = true
	}

	var annotatedTarget *TargetKey
	if in.AnnotatedTarget != nil {
		k := normalizeTargetKey(*in.AnnotatedTarget)
		annotatedTarget = &k
	}

	profilesByKey := make(map[profileIdentityKey]*unstructured.Unstructured, len(in.ClusterProfiles)+len(in.Profiles))
	for _, p := range in.ClusterProfiles {
		if isProfileObject(p) && p.GetKind() == "ClusterProfile" {
			profilesByKey[profileIdentityKey{kind: p.GetKind(), name: p.GetName()}] = p
		}
	}
	for _, p := range in.Profiles {
		if isProfileObject(p) && p.GetKind() == "Profile" {
			profilesByKey[profileIdentityKey{kind: p.GetKind(), namespace: p.GetNamespace(), name: p.GetName()}] = p
		}
	}

	var regs map[TargetKey]*unstructured.Unstructured
	if len(in.SveltosClusters) > 0 || len(in.CAPIClusters) > 0 {
		regs = indexRegistrations(in.SveltosClusters, in.CAPIClusters)
	}

	partial := false
	for _, sum := range in.Summaries {
		if !isSummaryObject(sum) {
			continue
		}
		ref, ok := SummaryTarget(sum)
		if !ok {
			continue
		}
		key := ref.Key()
		if !targetSet[key] {
			continue
		}
		if !in.Helm && annotatedTarget != nil && key != *annotatedTarget {
			continue
		}

		release, ok := matchSummaryRelease(in, sum)
		if !ok {
			continue
		}

		regScopeProvided := registrationReadActive(ref, in.SveltosClustersRead, in.CAPIClustersRead) ||
			((ref.Kind == "Cluster" || ref.Group == CAPIGroup) && len(in.CAPIClusters) > 0) ||
			((ref.Kind != "Cluster" && ref.Group != CAPIGroup) && len(in.SveltosClusters) > 0)
		regCovered := !regScopeProvided || registrationScopeCovers(ref, in.SveltosClustersRead, in.CAPIClustersRead)

		for _, owner := range sum.GetOwnerReferences() {
			if !acceptsManagerOwner(in, owner.Kind, owner.Name, owner.APIVersion) || owner.UID == "" {
				continue
			}
			ownerNS := ""
			if owner.Kind == "Profile" {
				if sum.GetNamespace() != "" && sum.GetNamespace() != ref.Namespace {
					continue
				}
				ownerNS = ref.Namespace
			}
			profile := profilesByKey[profileIdentityKey{kind: owner.Kind, namespace: ownerNS, name: owner.Name}]
			if profile == nil || string(profile.GetUID()) != string(owner.UID) {
				continue
			}

			evidence, message := classifyManagerEvidence(in, profile, sum, release)
			if evidence == "" {
				continue
			}
			if regScopeProvided {
				if !regCovered {
					partial = true
					continue
				}
				resolveRef := ref
				for _, mc := range extractClusterRefs(nestedSlice(profile.Object, "status", "matchingClusters")) {
					if normalizeTargetKey(mc.Key()) == key && mc.UID != "" {
						resolveRef.UID = mc.UID
						break
					}
				}
				resolved := ResolveRegistration(resolveRef, regs)
				if resolved.UIDMismatch || (resolved.Object != nil && SummaryPredatesRegistration(resolved.Object, sum)) {
					partial = true
					continue
				}
				if resolved.Object == nil {
					continue
				}
			}
			matches = append(matches, ManagerMatch{
				Profile: ObjectRef{
					Group:     ConfigGroup,
					Kind:      profile.GetKind(),
					Namespace: profile.GetNamespace(),
					Name:      profile.GetName(),
					UID:       string(profile.GetUID()),
				},
				ClusterSummary: ObjectRef{
					Group:     ConfigGroup,
					Kind:      "ClusterSummary",
					Namespace: sum.GetNamespace(),
					Name:      sum.GetName(),
					UID:       string(sum.GetUID()),
				},
				RegisteredAs: ref,
				Evidence:     evidence,
				Message:      clipDiagnostic(in.Redact, message, MaxDiagnosticBytes),
			})
		}
	}

	slices.SortFunc(matches, func(a, b ManagerMatch) int {
		return cmp.Or(
			cmp.Compare(managerEvidenceRank[a.Evidence], managerEvidenceRank[b.Evidence]),
			cmp.Compare(a.ClusterSummary.Namespace, b.ClusterSummary.Namespace),
			cmp.Compare(a.ClusterSummary.Name, b.ClusterSummary.Name),
			cmp.Compare(a.Profile.Kind, b.Profile.Kind),
			cmp.Compare(a.Profile.Namespace, b.Profile.Namespace),
			cmp.Compare(a.Profile.Name, b.Profile.Name),
		)
	})
	return matches, partial
}

func acceptsManagerOwner(in ManagersInput, kind, name, apiVersion string) bool {
	if (kind != "ClusterProfile" && kind != "Profile") ||
		resourceid.GroupFromAPIVersion(apiVersion) != ConfigGroup ||
		len(validation.IsDNS1123Subdomain(name)) != 0 {
		return false
	}
	return in.Helm || (in.OwnerKind == kind && in.OwnerName == name)
}

func matchSummaryRelease(in ManagersInput, sum *unstructured.Unstructured) (rawHelmRelease, bool) {
	if !in.Helm {
		return rawHelmRelease{}, true
	}
	for _, r := range readRawHelmReleases(sum) {
		if r.releaseNamespace == in.Namespace && r.releaseName == in.Name && (r.status == "Managing" || r.status == "Conflict") {
			return r, true
		}
	}
	// DryRun publishes no release status; the spec snapshot supports dryRun
	// evidence only for a literal release identity it names.
	if nestedString(sum.Object, "spec", "clusterProfileSpec", "syncMode") == "DryRun" {
		for _, item := range nestedSlice(sum.Object, "spec", "clusterProfileSpec", "helmCharts") {
			m, ok := item.(map[string]any)
			if !ok {
				continue
			}
			if nestedString(m, "releaseNamespace") == in.Namespace && nestedString(m, "releaseName") == in.Name {
				return rawHelmRelease{}, true
			}
		}
	}
	return rawHelmRelease{}, false
}

func findRawFeature(sum *unstructured.Unstructured, featureID string) map[string]any {
	for _, item := range nestedSlice(sum.Object, "status", "featureSummaries") {
		fm, ok := item.(map[string]any)
		if ok && nestedString(fm, "featureID") == featureID {
			return fm
		}
	}
	return nil
}

func matchObjectFeature(in ManagersInput, sum *unstructured.Unstructured) (map[string]any, bool) {
	specCopy := nestedMap(sum.Object, "spec", "clusterProfileSpec")
	resources := findRawFeature(sum, "Resources")
	kustomize := findRawFeature(sum, "Kustomize")
	hasResources := resources != nil || len(nestedSlice(specCopy, "policyRefs")) > 0
	hasKustomize := kustomize != nil || len(nestedSlice(specCopy, "kustomizationRefs")) > 0

	if hasResources && hasKustomize {
		var matched []string
		for _, item := range nestedSlice(sum.Object, "status", "deployedGVKs") {
			dm, ok := item.(map[string]any)
			if !ok {
				continue
			}
			fid := nestedString(dm, "featureID")
			if fid != "Resources" && fid != "Kustomize" {
				continue
			}
			for _, rawGVK := range nestedSlice(dm, "deployedGroupVersionKind") {
				gvk, ok := rawGVK.(string)
				if !ok {
					continue
				}
				kind, versionGroup, ok := strings.Cut(gvk, ".")
				_, group, versionOK := strings.Cut(versionGroup, ".")
				if ok && versionOK && kind == in.Kind && group == in.Group {
					// Record each matching deployedGVKs entry without deduplicating by
					// featureID so duplicate entries remain ambiguous.
					matched = append(matched, fid)
					break
				}
			}
		}
		if len(matched) == 1 {
			return findRawFeature(sum, matched[0]), true
		}
		// Annotations identify the profile but not which of the two features
		// owns this object; keep evidence at managing.
		return nil, true
	}
	if hasResources {
		return resources, true
	}
	return kustomize, hasKustomize
}

func classifyManagerEvidence(
	in ManagersInput,
	profile, sum *unstructured.Unstructured,
	release rawHelmRelease,
) (ManagerEvidence, string) {
	var featureMap map[string]any
	if in.Helm {
		featureMap = findRawFeature(sum, "Helm")
	} else {
		var ok bool
		featureMap, ok = matchObjectFeature(in, sum)
		if !ok {
			return "", ""
		}
	}

	dryRun := nestedString(profile.Object, "spec", "syncMode") == "DryRun" ||
		nestedString(sum.Object, "spec", "clusterProfileSpec", "syncMode") == "DryRun"
	ef := EffectiveFeatureState(featureMap, dryRun)
	rawFeatureMsg := nestedString(featureMap, "failureMessage")

	message := rawFeatureMsg
	if release.conflictMessage != "" {
		message = release.conflictMessage
	}

	switch {
	case dryRun:
		return EvidenceDryRun, message
	case IsPaused(profile):
		return EvidencePaused, message
	case release.status == "Conflict":
		return EvidenceConflict, cmp.Or(release.failureMessage, message)
	case ef.RawStatus == "Removed":
		return "", ""
	case ef.RawStatus == "Removing" || ef.RawStatus == "AgentRemoving" || sum.GetDeletionTimestamp() != nil:
		return EvidenceRemoving, message
	case in.Helm && strings.TrimSpace(release.failureMessage) != "":
		return EvidenceFailed, release.failureMessage
	case ef.Failing && in.Helm && !releaseFailed(sum, release, rawFeatureMsg, in.Namespace, in.Name):
		// One Helm feature covers every chart in the profile; a sibling's
		// failure is not attributed to this release.
		return EvidenceManaging, ""
	case ef.Failing:
		return EvidenceFailed, cmp.Or(release.failureMessage, message)
	case in.Helm && release.status == "Managing" && ef.RawStatus == "Provisioned":
		return EvidenceProvisioned, message
	default:
		return EvidenceManaging, message
	}
}

func releaseFailed(sum *unstructured.Unstructured, release rawHelmRelease, featureMessage, namespace, name string) bool {
	if release.failureMessage != "" {
		return true
	}
	releases := readRawHelmReleases(sum)
	if slices.ContainsFunc(releases, func(r rawHelmRelease) bool { return r.failureMessage != "" }) {
		return false
	}
	if messageNamesRelease(featureMessage, namespace, name) {
		return true
	}
	charts := nestedSlice(sum.Object, "spec", "clusterProfileSpec", "helmCharts")
	return len(releases) <= 1 && len(charts) == 1
}

// messageNamesRelease finds "releaseNamespace=<ns>, releaseName=<name>" with
// a release-name boundary so "redis" does not match "redis-canary".
func messageNamesRelease(message, namespace, name string) bool {
	needle := "releaseNamespace=" + namespace + ", releaseName=" + name
	for rest := message; ; {
		i := strings.Index(rest, needle)
		if i < 0 {
			return false
		}
		rest = rest[i+len(needle):]
		if rest == "" || !isReleaseNameByte(rest[0]) {
			return true
		}
	}
}

func isReleaseNameByte(c byte) bool {
	return c == '-' || c == '.' || c == '_' || ('a' <= c && c <= 'z') || ('A' <= c && c <= 'Z') || ('0' <= c && c <= '9')
}
