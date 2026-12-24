package sveltos

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

var resourceConflictPattern = regexp.MustCompile(`The Sveltos profile currently deploying this resource is (ClusterProfile|Profile) ([a-z0-9][a-z0-9.-]*)(?:;|[[:space:]]|$)`)

var resourceConflictSourcePrefix = regexp.MustCompile(`^processing (?:ConfigMap|Secret) [^:\r\n]+: `)
var resourceConflictSourceNote = regexp.MustCompile(`[[:space:]]*This resource is currently deployed because of [^\r\n]*`)

func resourceConflictOwner(message, namespace string) Ref {
	matches := resourceConflictPattern.FindAllStringSubmatch(message, 2)
	if len(matches) != 1 {
		return Ref{}
	}
	kind, name := matches[0][1], matches[0][2]
	if kind == "ClusterProfile" {
		namespace = ""
	} else if namespace == "" {
		return Ref{}
	}
	return Ref{Group: ConfigGroup, Kind: kind, Namespace: namespace, Name: name}
}

func withoutConflictOwner(message string) string {
	if !resourceConflictPattern.MatchString(message) {
		return message
	}
	message = resourceConflictSourcePrefix.ReplaceAllString(message, "")
	message = resourceConflictSourceNote.ReplaceAllString(message, "")
	return strings.TrimSpace(resourceConflictPattern.ReplaceAllString(message, "The Sveltos profile currently deploying this resource is another profile."))
}

func withoutHelmConflictOwners(message string, conflicts []rawHelmRelease) string {
	for _, conflict := range conflicts {
		if conflict.conflictMessage != "" {
			message = strings.ReplaceAll(message, conflict.conflictMessage, "already managed by another profile")
		}
	}
	return message
}

func isCleanupStatus(status string) bool {
	return status == "Removing" || status == "AgentRemoving" || status == "Removed"
}

// EffectiveFeatureState classifies a single entry from ClusterSummary
// status.featureSummaries. It accounts for retry cycles (Provisioning with
// failureMessage and consecutiveFailures > 0) and normalizes benign DryRun
// statuses without erasing real retry failures.
func EffectiveFeatureState(f map[string]any, dryRun bool) EffectiveFeature {
	if f == nil {
		return EffectiveFeature{DisplayStatus: "Not reported"}
	}
	featureID := nestedString(f, "featureID")
	rawStatus := nestedString(f, "status")
	failureMsg := nestedString(f, "failureMessage")
	failureReason := nestedString(f, "failureReason")
	consecutiveFailures, _ := nestedInt64(f, "consecutiveFailures")
	rawTime := nestedString(f, "lastAppliedTime")

	benignDryRun := dryRun && failureMsg == dryRunMessage && (rawStatus == "Failed" || rawStatus == "FailedNonRetriable" || rawStatus == "Provisioning")
	// A retry sets the feature back to Provisioning while retaining the last
	// failure message and consecutive failure count.
	retrying := rawStatus == "Provisioning" && failureMsg != "" && consecutiveFailures > 0 && !benignDryRun
	nonRetriable := rawStatus == "FailedNonRetriable" && !benignDryRun
	failing := ((rawStatus == "Failed" || rawStatus == "FailedNonRetriable") && !benignDryRun) || retrying
	cleaning := isCleanupStatus(rawStatus)

	// Sveltos writes lastAppliedTime in the failure branch too; only promote it
	// as a successful apply time when the feature actually reports Provisioned.
	var lastAppliedTime, lastAttempt string
	if rawTime != "" {
		switch {
		case rawStatus == "Provisioned" && !dryRun && !failing && !cleaning:
			lastAppliedTime = rawTime
		case failing || retrying || dryRun:
			lastAttempt = rawTime
		}
	}

	ef := EffectiveFeature{
		FeatureID:           featureID,
		RawStatus:           rawStatus,
		Failing:             failing,
		Retrying:            retrying,
		NonRetriable:        nonRetriable,
		Cleaning:            cleaning,
		FailureMessage:      failureMsg,
		FailureReason:       failureReason,
		ConsecutiveFailures: consecutiveFailures,
		LastAppliedTime:     lastAppliedTime,
		LastAttemptTime:     lastAttempt,
	}

	switch {
	case dryRun && (benignDryRun || (rawStatus == "Provisioning" && !retrying)):
		ef.DisplayStatus = "Dry run"
		ef.FailureMessage = ""
		ef.FailureReason = ""
	case retrying:
		ef.DisplayStatus = "Failed · retrying"
	case rawStatus == "":
		ef.DisplayStatus = "Not reported"
	default:
		ef.DisplayStatus = rawStatus
	}
	return ef
}

func configuredFeatureIDs(spec map[string]any) []string {
	if spec == nil {
		return nil
	}
	var ids []string
	if len(nestedSlice(spec, "policyRefs")) > 0 {
		ids = append(ids, "Resources")
	}
	if len(nestedSlice(spec, "helmCharts")) > 0 {
		ids = append(ids, "Helm")
	}
	if len(nestedSlice(spec, "kustomizationRefs")) > 0 {
		ids = append(ids, "Kustomize")
	}
	return ids
}

func evaluateFeatures(spec map[string]any, summary *unstructured.Unstructured, dryRun bool, redact func(string) string) ([]EffectiveFeature, []FeatureDetail) {
	if summary == nil {
		return nil, []FeatureDetail{}
	}
	rawFeatures := nestedSlice(summary.Object, "status", "featureSummaries")
	helmNeedsRedeploy := anyHelmNeedsRedeploy(summary)
	order := make([]string, 0, len(rawFeatures)+3)
	byID := make(map[string]EffectiveFeature, len(rawFeatures)+3)
	driftByID := make(map[string]*FeatureDrift, len(rawFeatures))

	for _, item := range rawFeatures {
		fm, ok := item.(map[string]any)
		if !ok {
			continue
		}
		ef := EffectiveFeatureState(fm, dryRun)
		if _, exists := byID[ef.FeatureID]; !exists {
			order = append(order, ef.FeatureID)
		}
		byID[ef.FeatureID] = ef
		if drift := extractFeatureDrift(fm, helmNeedsRedeploy); drift != nil {
			driftByID[ef.FeatureID] = drift
		} else {
			delete(driftByID, ef.FeatureID)
		}
	}

	for _, id := range configuredFeatureIDs(spec) {
		if _, exists := byID[id]; !exists {
			order = append(order, id)
			byID[id] = EffectiveFeature{
				FeatureID:     id,
				DisplayStatus: "Not reported",
			}
		}
	}

	effective := make([]EffectiveFeature, 0, len(order))
	details := make([]FeatureDetail, 0, len(order))
	for _, id := range order {
		ef := byID[id]
		effective = append(effective, ef)
		details = append(details, FeatureDetail{
			FeatureID:           ef.FeatureID,
			Status:              ef.DisplayStatus,
			Failing:             ef.Failing,
			Retrying:            ef.Retrying,
			FailureMessage:      clipDiagnostic(redact, withoutConflictOwner(ef.FailureMessage), maxDiagnosticBytes),
			FailureReason:       clipDiagnostic(redact, ef.FailureReason, maxDiagnosticBytes),
			ConsecutiveFailures: ef.ConsecutiveFailures,
			LastAppliedTime:     ef.LastAppliedTime,
			LastAttemptTime:     ef.LastAttemptTime,
			Drift:               driftByID[id],
		})
	}
	return effective, details
}

func anyHelmNeedsRedeploy(summary *unstructured.Unstructured) bool {
	if summary == nil {
		return false
	}
	for _, item := range nestedSlice(summary.Object, "status", "helmReleaseSummaries") {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if needs, _ := nestedBool(m, "needsRedeploy"); needs {
			return true
		}
	}
	return false
}

func extractFeatureDrift(f map[string]any, helmNeedsRedeploy bool) *FeatureDrift {
	history := nestedMap(f, "driftHistory")
	if history == nil {
		return nil
	}
	lastDetected := nestedString(history, "lastDetectedTime")
	if lastDetected == "" {
		return nil
	}
	rawStatus := nestedString(f, "status")
	featureID := nestedString(f, "featureID")
	lastDetectedTime, ldOK := parseTimestamp(lastDetected)
	// Sveltos resets feature status to Provisioning (and helmReleaseSummaries[].needsRedeploy
	// to true) when ingesting drift, and returns to Provisioned only after redeploy succeeds.
	// Trust that state instead of comparing spoke detectedTime against mgmt lastAppliedTime.
	reconciled := rawStatus == "Provisioned" && (featureID != "Helm" || !helmNeedsRedeploy)

	truncated, _ := nestedBool(history, "truncated")
	rawResources := nestedSlice(history, "resources")
	var latest, other []DriftResourceRef
	allEarlier := true
	for i, item := range rawResources {
		if i >= maxSpecSummaryItems {
			truncated = true
			break
		}
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		dtStr := nestedString(m, "detectedTime")
		ref := DriftResourceRef{
			Group:        nestedString(m, "group"),
			Kind:         nestedString(m, "kind"),
			Namespace:    nestedString(m, "namespace"),
			Name:         nestedString(m, "name"),
			DetectedTime: dtStr,
		}
		dt, dtOK := parseTimestamp(dtStr)
		isLatest := (ldOK && dtOK && dt.Equal(lastDetectedTime)) || (!ldOK && dtStr == lastDetected)
		if isLatest {
			latest = append(latest, ref)
		} else {
			if !ldOK || !dtOK || !dt.Before(lastDetectedTime) {
				allEarlier = false
			}
			other = append(other, ref)
		}
	}

	otherLabel := ""
	if len(other) > 0 {
		if allEarlier {
			otherLabel = "Earlier"
		} else {
			otherLabel = "Other detections"
		}
	}

	return &FeatureDrift{
		LastDetected: lastDetected,
		Reconciled:   reconciled,
		Truncated:    truncated,
		Latest:       latest,
		Other:        other,
		OtherLabel:   otherLabel,
	}
}

func isSummaryCleaning(summary *unstructured.Unstructured) bool {
	if summary == nil {
		return false
	}
	if summary.GetDeletionTimestamp() != nil {
		return true
	}
	for _, item := range nestedSlice(summary.Object, "status", "featureSummaries") {
		fm, ok := item.(map[string]any)
		if ok && isCleanupStatus(nestedString(fm, "status")) {
			return true
		}
	}
	return false
}

type rawHelmRelease struct {
	valuesHash, appliedContentHash, stagedContentHash string
	releaseNamespace                                  string
	releaseName                                       string
	status                                            string
	conflictMessage                                   string
	failureMessage                                    string
	chartVersion                                      string
	latestVersion                                     string
}

func readRawHelmReleases(summary *unstructured.Unstructured) []rawHelmRelease {
	if summary == nil {
		return nil
	}
	raw := nestedSlice(summary.Object, "status", "helmReleaseSummaries")
	if len(raw) == 0 {
		return nil
	}
	out := make([]rawHelmRelease, 0, len(raw))
	for _, item := range raw {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		out = append(out, rawHelmRelease{
			releaseNamespace:   nestedString(m, "releaseNamespace"),
			releaseName:        nestedString(m, "releaseName"),
			status:             nestedString(m, "status"),
			conflictMessage:    nestedString(m, "conflictMessage"),
			failureMessage:     nestedString(m, "failureMessage"),
			chartVersion:       nestedString(m, "chartVersion"),
			valuesHash:         nestedString(m, "valuesHash"),
			appliedContentHash: nestedString(m, "appliedContentHash"),
			stagedContentHash:  nestedString(m, "stagedContentHash"),
			latestVersion:      nestedString(m, "latestVersion"),
		})
	}
	return out
}

func hasMatchingInstallChart(summary *unstructured.Unstructured, releaseNamespace, releaseName string) bool {
	if summary == nil {
		return false
	}
	for _, item := range nestedSlice(summary.Object, "spec", "clusterProfileSpec", "helmCharts") {
		m, ok := item.(map[string]any)
		if !ok {
			continue
		}
		if nestedString(m, "helmChartAction") == "Install" &&
			nestedString(m, "releaseNamespace") == releaseNamespace &&
			nestedString(m, "releaseName") == releaseName {
			return true
		}
	}
	return false
}

func evaluateHelmReleases(summary *unstructured.Unstructured, features []EffectiveFeature, summaryDryRun bool, redact func(string) string) ([]HelmReleaseDetail, []rawHelmRelease) {
	raw := readRawHelmReleases(summary)
	if len(raw) == 0 {
		return nil, nil
	}
	var helmFailure string
	for _, f := range features {
		if f.FeatureID == "Helm" {
			helmFailure = strings.TrimRightFunc(clipDiagnostic(redact, withoutConflictOwner(f.FailureMessage), maxDiagnosticBytes), unicode.IsSpace)
			break
		}
	}

	details := make([]HelmReleaseDetail, 0, len(raw))
	var conflicts []rawHelmRelease
	for _, r := range raw {
		if r.status == "Conflict" {
			conflicts = append(conflicts, r)
		}
		failure := strings.TrimSpace(r.failureMessage)
		sentFailure := clipDiagnostic(redact, withoutConflictOwner(r.failureMessage), maxDiagnosticBytes)
		sentFailureTrimmed := strings.TrimSpace(sentFailure)
		// Compare against the redacted, clipped text actually sent, and require
		// the feature failure to name this exact release so a shared suffix on
		// another release is never suppressed.
		repeats := helmFeatureRepeatsReleaseFailure(helmFailure, r.releaseNamespace, r.releaseName, sentFailureTrimmed)
		installFailed := failure != "" && r.status == "Managing" && r.chartVersion == "" &&
			hasMatchingInstallChart(summary, r.releaseNamespace, r.releaseName)

		var statusLabel string
		switch {
		case failure != "":
			if installFailed {
				statusLabel = "Install failed"
			} else {
				statusLabel = "Reconciliation failed"
			}
		case r.status == "Managing":
			statusLabel = "Managing"
		case r.status == "Conflict" && summaryDryRun:
			statusLabel = "Would conflict"
		default:
			statusLabel = r.status
		}

		conflictMessage := ""
		if r.status == "Conflict" {
			conflictMessage = "Already managed by another profile"
		}
		details = append(details, HelmReleaseDetail{
			ReleaseNamespace:      r.releaseNamespace,
			ReleaseName:           r.releaseName,
			Status:                statusLabel,
			RawStatus:             r.status,
			ChartVersion:          r.chartVersion,
			LatestVersion:         r.latestVersion,
			ConflictMessage:       conflictMessage,
			FailureMessage:        sentFailure,
			RepeatsFeatureFailure: repeats,
		})
	}
	return details, conflicts
}

func helmFeatureRepeatsReleaseFailure(helmFailure, releaseNamespace, releaseName, sentFailure string) bool {
	if sentFailure == "" || helmFailure == "" || releaseName == "" {
		return false
	}
	if !strings.HasSuffix(helmFailure, sentFailure) {
		return false
	}
	prefix := strings.TrimSuffix(helmFailure, sentFailure)
	if len(prefix) == 0 || isIdentChar(prefix[len(prefix)-1]) {
		return false
	}
	return helmFailureNamesRelease(prefix, releaseNamespace, releaseName)
}

func helmFailureNamesRelease(prefix, releaseNamespace, releaseName string) bool {
	if strings.Contains(prefix, "releaseName=") || strings.Contains(prefix, "releaseNamespace=") {
		if !containsBoundedToken(prefix, "releaseName="+releaseName) {
			return false
		}
		if releaseNamespace == "" {
			return !strings.Contains(prefix, "releaseNamespace=") || containsBoundedToken(prefix, "releaseNamespace=")
		}
		return containsBoundedToken(prefix, "releaseNamespace="+releaseNamespace)
	}
	if releaseNamespace == "" {
		return false
	}
	return containsBoundedToken(prefix, releaseNamespace+"/"+releaseName)
}

func isIdentChar(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') ||
		b == '-' || b == '_' || b == '.' || b == '/'
}

func containsBoundedToken(s, token string) bool {
	if token == "" {
		return false
	}
	for offset := 0; offset < len(s); {
		idx := strings.Index(s[offset:], token)
		if idx < 0 {
			return false
		}
		start := offset + idx
		end := start + len(token)
		if (start == 0 || !isIdentChar(s[start-1])) && (end == len(s) || !isIdentChar(s[end])) {
			return true
		}
		offset = start + 1
	}
	return false
}

func pendingFeatureIDs(summary *unstructured.Unstructured) []string {
	if summary == nil {
		return nil
	}
	var ids []string
	for _, item := range nestedSlice(summary.Object, "status", "pendingFeatures") {
		feature, ok := item.(map[string]any)
		if !ok {
			continue
		}
		id := nestedString(feature, "featureID")
		if id != "" || nestedString(feature, "reason") != "" ||
			nestedString(feature, "message") != "" {
			ids = append(ids, id)
			continue
		}
		items := nestedSlice(feature, "items")
		for _, item := range items[:min(len(items), maxSpecSummaryItems)] {
			if _, ok := item.(map[string]any); ok {
				ids = append(ids, "")
				break
			}
		}
	}
	return ids
}

// pendingFeatures reads the changes Sveltos recorded as waiting on a paused summary.
// A waiting chart's detail can repeat a conflict message, so profile names are
// removed from it the same way as from the conflict itself.
func pendingFeatures(summary *unstructured.Unstructured, conflicts []rawHelmRelease, redact func(string) string) []PendingFeature {
	if summary == nil || !isPaused(summary) {
		return nil
	}
	clip := func(s string) string {
		return clipDiagnostic(redact, withoutHelmConflictOwners(withoutConflictOwner(s), conflicts), maxDiagnosticBytes)
	}
	var out []PendingFeature
	for _, raw := range nestedSlice(summary.Object, "status", "pendingFeatures") {
		feature, ok := raw.(map[string]any)
		if !ok {
			continue
		}
		items := collectSpecMaps(nestedSlice(feature, "items"), func(m map[string]any) (PendingItem, bool) {
			item := PendingItem{
				Kind:      truncateDiagnostic(nestedString(m, "kind"), maxSpecStringBytes),
				Namespace: truncateDiagnostic(nestedString(m, "namespace"), maxSpecStringBytes),
				Name:      truncateDiagnostic(nestedString(m, "name"), maxSpecStringBytes),
				Change:    truncateDiagnostic(nestedString(m, "change"), maxSpecStringBytes),
				Detail:    clip(nestedString(m, "detail")),
			}
			return item, item.Kind != "" && item.Name != ""
		})
		itemsTruncated, _ := nestedBool(feature, "itemsTruncated")
		pending := PendingFeature{
			FeatureID: truncateDiagnostic(nestedString(feature, "featureID"), maxSpecStringBytes),
			Reason:    truncateDiagnostic(nestedString(feature, "reason"), maxSpecStringBytes),
			Message:   clip(nestedString(feature, "message")),
			Items:     items,

			ItemsTruncated: itemsTruncated,
		}
		if pending.FeatureID != "" || pending.Reason != "" || pending.Message != "" || items.Total > 0 {
			out = append(out, pending)
		}
	}
	return out
}

func hasReportedFeature(features []EffectiveFeature) bool {
	for _, f := range features {
		if f.RawStatus != "" {
			return true
		}
	}
	return false
}

func helmConflictExplainsFailure(message string, conflicts []rawHelmRelease) bool {
	trimmed := strings.TrimSpace(message)
	if trimmed == "" || len(conflicts) == 0 {
		return false
	}
	lines := strings.Split(trimmed, "\n")
	matchedAny := false
	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		if !strings.HasPrefix(line, "cannot manage chart ") {
			return false
		}
		lineMatched := false
		for _, r := range conflicts {
			if helmConflictLineMatches(line, r) {
				lineMatched = true
				break
			}
		}
		if !lineMatched {
			return false
		}
		matchedAny = true
	}
	return matchedAny
}

func helmConflictLineMatches(line string, r rawHelmRelease) bool {
	prefix := fmt.Sprintf("cannot manage chart %s/%s.", r.releaseNamespace, r.releaseName)
	if r.conflictMessage == "" {
		return line == prefix
	}
	msg := strings.TrimSpace(r.conflictMessage)
	return line == prefix+" "+msg+"." || line == prefix+" "+msg
}

func meaningfulDependencies(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "no dependencies" || trimmed == "All dependencies deployed" {
		return ""
	}
	return trimmed
}

func summaryDependsOn(summary *unstructured.Unstructured, fallback []string) []string {
	if summary != nil {
		if specCopy := nestedMap(summary.Object, "spec", "clusterProfileSpec"); specCopy != nil {
			return nestedStringSlice(specCopy, "dependsOn")
		}
	}
	return fallback
}

func dependencyBlockers(dependencies string, dependsOn []string) []string {
	if dependencies == "" || len(dependsOn) == 0 {
		return nil
	}
	words := make(map[string]bool)
	for token := range strings.FieldsFuncSeq(dependencies, func(r rune) bool {
		return unicode.IsSpace(r) || r == ',' || r == ';'
	}) {
		w := strings.TrimRight(token, ".:")
		if w != "" {
			words[w] = true
		}
	}
	var named []string
	for _, dep := range dependsOn {
		if words[dep] {
			named = append(named, dep)
		}
	}
	if len(named) > 0 {
		return named
	}
	return slices.Clone(dependsOn)
}
