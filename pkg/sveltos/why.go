package sveltos

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/resourceid"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/selection"
)

const (
	invalidSelectorReason    = "The selector is invalid, so Sveltos stops reconciling this profile"
	terminatingProfileReason = "Profile is being deleted"
)

type selectorClause struct {
	key            string
	operator       string
	values         []string
	fromMatchLabel bool
	invalid        bool
}

type profileDepKey struct {
	kind      string
	namespace string
	name      string
}

type setLookupKey struct {
	kind      string
	namespace string
	name      string
}

type compactTargetingOutcome struct {
	verdict      TargetingVerdict
	recorded     RecordedTargeting
	disagreement bool
}

// clusterTargetingIndex pre-indexes set membership, reverse dependsOn edges,
// and registration eligibility once for a single target cluster so evaluating
// many profiles stays O(profiles + edges + sets) rather than O(profiles^2).
type clusterTargetingIndex struct {
	cluster               ClusterRef
	key                   TargetKey
	clusterLabel          string
	registration          *unstructured.Unstructured
	regLabels             map[string]string
	eligibilityChecks     []TargetingCheck
	eligibilityOutcome    TargetingVerdict
	clusterPaused         bool
	disconnected          bool
	capiOnboardAnnotation *string
	autoDeploy            *bool

	setPresent        map[setLookupKey]bool
	setSelected       map[setLookupKey]bool
	smallestDependent map[profileDepKey]string
	siblingVisits     int
}

func newClusterTargetingIndex(
	cluster ClusterRef,
	registration *unstructured.Unstructured,
	clusterProfiles, profiles []*unstructured.Unstructured,
	clusterSets, sets []*unstructured.Unstructured,
	autoDeploy *bool,
	capiOnboardAnnotation *string,
) *clusterTargetingIndex {
	if cluster.Group == "" {
		cluster.Group = normalizeTargetKey(cluster.Key()).Group
	}
	key := normalizeTargetKey(cluster.Key())
	clusterLabel := cluster.Name
	if cluster.Namespace != "" {
		clusterLabel = cluster.Namespace + "/" + cluster.Name
	}

	eligChecks, eligOutcome := buildEligibilityChecks(registration, capiOnboardAnnotation)

	idx := &clusterTargetingIndex{
		cluster:               cluster,
		key:                   key,
		clusterLabel:          clusterLabel,
		registration:          registration,
		eligibilityChecks:     eligChecks,
		eligibilityOutcome:    eligOutcome,
		clusterPaused:         isClusterPaused(registration),
		disconnected:          isSveltosClusterObject(registration) && ReadRegistrationConnection(registration).Disconnected,
		capiOnboardAnnotation: capiOnboardAnnotation,
		autoDeploy:            autoDeploy,
		setPresent:            make(map[setLookupKey]bool, len(clusterSets)+len(sets)),
		setSelected:           make(map[setLookupKey]bool),
		smallestDependent:     make(map[profileDepKey]string),
	}
	if registration != nil {
		idx.regLabels = registration.GetLabels()
	}

	indexSetList := func(list []*unstructured.Unstructured) {
		for _, s := range list {
			if s == nil || resourceid.GroupFromAPIVersion(s.GetAPIVersion()) != ClusterGroup {
				continue
			}
			kind := s.GetKind()
			if kind != "ClusterSet" && kind != "Set" {
				continue
			}
			sk := setLookupKey{kind: kind, namespace: s.GetNamespace(), name: s.GetName()}
			idx.setPresent[sk] = true
			if hasClusterRef(extractClusterRefs(nestedSlice(s.Object, "status", "selectedClusterRefs")), key) {
				idx.setSelected[sk] = true
			}
		}
	}
	indexSetList(clusterSets)
	indexSetList(sets)

	indexProfileList := func(list []*unstructured.Unstructured) {
		for _, other := range list {
			idx.siblingVisits++
			if !isProfileObject(other) {
				continue
			}
			otherName := other.GetName()
			if otherName == "" {
				continue
			}
			deps := nestedStringSlice(other.Object, "spec", "dependsOn")
			if len(deps) == 0 {
				continue
			}
			if !hasClusterRef(extractClusterRefs(nestedSlice(other.Object, "status", "matchingClusters")), key) {
				continue
			}
			otherKind := other.GetKind()
			otherNS := other.GetNamespace()
			for _, depName := range deps {
				idx.siblingVisits++
				if depName == "" || depName == otherName {
					continue
				}
				dk := profileDepKey{kind: otherKind, namespace: otherNS, name: depName}
				if cur, ok := idx.smallestDependent[dk]; !ok || otherName < cur {
					idx.smallestDependent[dk] = otherName
				}
			}
		}
	}
	indexProfileList(clusterProfiles)
	indexProfileList(profiles)

	return idx
}

func buildEligibilityChecks(reg *unstructured.Unstructured, capiOnboardAnnotation *string) ([]TargetingCheck, TargetingVerdict) {
	eligVerdict, eligText := registrationSelectorEligibility(reg)
	checks := []TargetingCheck{{
		Result: eligVerdict,
		Kind:   "eligibility",
		Text:   eligText,
	}}
	if reg != nil && reg.GetDeletionTimestamp() == nil && isCAPIClusterObject(reg) {
		switch {
		case capiOnboardAnnotation == nil:
			checks = append(checks, TargetingCheck{
				Result: VerdictUnknown,
				Kind:   "eligibility",
				Text:   "Sveltos’ Cluster API onboarding setting is unreadable",
			})
		case *capiOnboardAnnotation != "":
			annKey := *capiOnboardAnnotation
			if _, present := reg.GetAnnotations()[annKey]; present {
				checks = append(checks, TargetingCheck{
					Result: VerdictMatch,
					Kind:   "eligibility",
					Key:    annKey,
					Text:   fmt.Sprintf("Cluster has onboarding annotation %s", annKey),
				})
			} else {
				checks = append(checks, TargetingCheck{
					Result: VerdictNoMatch,
					Kind:   "eligibility",
					Key:    annKey,
					Text:   fmt.Sprintf("Cluster lacks onboarding annotation %s", annKey),
				})
			}
		}
	}
	outcome := VerdictMatch
	for _, c := range checks {
		if c.Result == VerdictNoMatch {
			return checks, VerdictNoMatch
		}
		if c.Result == VerdictUnknown {
			outcome = VerdictUnknown
		}
	}
	return checks, outcome
}

// ExplainTargeting evaluates why a ClusterProfile or Profile does or does not
// target a cluster, comparing Radar's evaluation against Sveltos' recorded
// status.matchingClusters.
func ExplainTargeting(in TargetingInput) TargetExplanation {
	cluster := in.Cluster
	if cluster.Group == "" {
		cluster.Group = normalizeTargetKey(cluster.Key()).Group
	}
	if in.Profile == nil {
		msg := clipDiagnostic(in.Redact, "Profile is unreadable", MaxDiagnosticBytes)
		return TargetExplanation{
			Ref:      cluster,
			Verdict:  VerdictUnknown,
			Reason:   msg,
			Checks:   []TargetingCheck{{Result: VerdictUnknown, Kind: "profile", Text: msg}},
			Recorded: RecordedNoMatch,
		}
	}

	var cps, ps []*unstructured.Unstructured
	if in.Profile.GetKind() == "Profile" {
		ps = in.RelatedProfiles
	} else {
		cps = in.RelatedProfiles
	}
	var csets, nsets []*unstructured.Unstructured
	if in.Profile.GetKind() == "Profile" {
		nsets = in.Sets
	} else {
		csets = in.Sets
	}
	idx := newClusterTargetingIndex(
		cluster,
		in.Registration,
		cps,
		ps,
		csets,
		nsets,
		in.AutoDeployDependencies,
		in.CAPIOnboardAnnotation,
	)

	namespaced := in.Profile.GetKind() == "Profile"
	profileNS := in.Profile.GetNamespace()
	setScopeRead := in.SetRead.ClusterComplete
	siblingScopeRead := in.SiblingProfilesRead.ClusterComplete
	if namespaced {
		setScopeRead = in.SetRead.coversNamespace(profileNS)
		siblingScopeRead = in.SiblingProfilesRead.coversNamespace(profileNS)
	}
	return idx.explainFull(in.Profile, in.Summary, in.Delivery, setScopeRead, siblingScopeRead, in.Redact)
}

func (idx *clusterTargetingIndex) recordedFor(profile *unstructured.Unstructured, knownRecorded *RecordedTargeting) (RecordedTargeting, bool) {
	profilePaused := IsPaused(profile)
	if knownRecorded != nil {
		return *knownRecorded, profilePaused
	}
	matchingRaw := nestedSlice(profile.Object, "status", "matchingClusters")
	matchingPresent := hasNonNilField(profile.Object, "status", "matchingClusters")
	matchingRefs := extractClusterRefs(matchingRaw)
	if hasClusterRef(matchingRefs, idx.key) {
		return RecordedMatch, profilePaused
	}
	if profilePaused && !matchingPresent {
		return RecordedNotEvaluated, profilePaused
	}
	return RecordedNoMatch, profilePaused
}

func (idx *clusterTargetingIndex) explainCompact(
	profile *unstructured.Unstructured,
	knownRecorded *RecordedTargeting,
	setScopeRead bool,
	siblingScopeRead bool,
) compactTargetingOutcome {
	if profile == nil {
		return compactTargetingOutcome{verdict: VerdictUnknown, recorded: RecordedNoMatch}
	}
	recorded, _ := idx.recordedFor(profile, knownRecorded)
	if profile.GetDeletionTimestamp() != nil {
		return compactTargetingOutcome{
			verdict:      VerdictNoMatch,
			recorded:     recorded,
			disagreement: false,
		}
	}

	// Sveltos converts and validates the entire clusterSelector before reading
	// explicit refs or sets, aborting reconciliation on any conversion error.
	clauses := extractSelectorClauses(profile)
	for _, c := range clauses {
		if !isValidSelectorClause(c) {
			return compactTargetingOutcome{
				verdict:      VerdictUnknown,
				recorded:     recorded,
				disagreement: false,
			}
		}
	}

	namespaced := profile.GetKind() == "Profile"
	profileNS := profile.GetNamespace()
	if namespaced && idx.cluster.Namespace != profileNS {
		disagreement := recorded != RecordedNotEvaluated && string(VerdictNoMatch) != string(recorded)
		return compactTargetingOutcome{
			verdict:      VerdictNoMatch,
			recorded:     recorded,
			disagreement: disagreement,
		}
	}

	if explicitRefMatches(profile, namespaced, profileNS, idx.key) {
		return makeCompactOutcome(VerdictMatch, recorded)
	}

	hasUnknown := false
	setKind := "ClusterSet"
	if namespaced {
		setKind = "Set"
	}
	switch idx.evaluateSetRefsCompact(profile, setKind, profileNS, setScopeRead) {
	case VerdictMatch:
		return makeCompactOutcome(VerdictMatch, recorded)
	case VerdictUnknown:
		hasUnknown = true
	}

	if len(clauses) > 0 {
		switch idx.evaluateValidSelectorCompact(clauses) {
		case VerdictMatch:
			return makeCompactOutcome(VerdictMatch, recorded)
		case VerdictUnknown:
			hasUnknown = true
		}
	}

	switch idx.evaluateDependentCompact(profile, profileNS, siblingScopeRead) {
	case VerdictMatch:
		return makeCompactOutcome(VerdictMatch, recorded)
	case VerdictUnknown:
		hasUnknown = true
	}

	if hasUnknown {
		return makeCompactOutcome(VerdictUnknown, recorded)
	}
	return makeCompactOutcome(VerdictNoMatch, recorded)
}

func makeCompactOutcome(verdict TargetingVerdict, recorded RecordedTargeting) compactTargetingOutcome {
	disagreement := verdict != VerdictUnknown &&
		recorded != RecordedNotEvaluated &&
		string(verdict) != string(recorded)
	return compactTargetingOutcome{
		verdict:      verdict,
		recorded:     recorded,
		disagreement: disagreement,
	}
}

func (idx *clusterTargetingIndex) explainFull(
	profile *unstructured.Unstructured,
	summary *unstructured.Unstructured,
	delivery *TargetSummary,
	setScopeRead bool,
	siblingScopeRead bool,
	redact func(string) string,
) TargetExplanation {
	if profile == nil {
		msg := clipDiagnostic(redact, "Profile is unreadable", MaxDiagnosticBytes)
		return TargetExplanation{
			Ref:      idx.cluster,
			Verdict:  VerdictUnknown,
			Reason:   msg,
			Checks:   []TargetingCheck{{Result: VerdictUnknown, Kind: "profile", Text: msg}},
			Recorded: RecordedNoMatch,
		}
	}

	recorded, profilePaused := idx.recordedFor(profile, nil)

	var deliveryCopy *TargetSummary
	if delivery != nil {
		d := *delivery
		d.Reason = clipDiagnostic(redact, d.Reason, MaxDiagnosticBytes)
		deliveryCopy = &d
	}
	summaryPaused := summary != nil && IsPaused(summary)

	redactCheck := func(c TargetingCheck) TargetingCheck {
		c.Text = clipDiagnostic(redact, c.Text, MaxDiagnosticBytes)
		c.Key = clipDiagnostic(redact, c.Key, maxSpecStringBytes)
		c.Set = clipDiagnostic(redact, c.Set, maxSpecStringBytes)
		c.Ref = clipDiagnostic(redact, c.Ref, maxSpecStringBytes)
		return c
	}

	if profile.GetDeletionTimestamp() != nil {
		msg := clipDiagnostic(redact, terminatingProfileReason, MaxDiagnosticBytes)
		return TargetExplanation{
			Ref:           idx.cluster,
			Verdict:       VerdictNoMatch,
			Reason:        msg,
			Checks:        []TargetingCheck{{Result: VerdictNoMatch, Kind: "profile", Text: msg}},
			Recorded:      recorded,
			Disagreement:  false,
			Delivery:      deliveryCopy,
			ProfilePaused: profilePaused,
			SummaryPaused: summaryPaused,
			ClusterPaused: idx.clusterPaused,
			Disconnected:  idx.disconnected,
		}
	}

	// Validate the entire selector first, matching Sveltos' reconciliation order
	// (selector conversion fails before explicit refs or sets are merged).
	clauses := extractSelectorClauses(profile)
	var invalidChecks []TargetingCheck
	for _, c := range clauses {
		if !isValidSelectorClause(c) {
			invalidChecks = append(invalidChecks, redactCheck(TargetingCheck{
				Result: VerdictUnknown,
				Kind:   "selector",
				Key:    c.key,
				Text:   formatSelectorClause(c) + " cannot be evaluated",
			}))
		}
	}
	if len(invalidChecks) > 0 {
		return TargetExplanation{
			Ref:           idx.cluster,
			Verdict:       VerdictUnknown,
			Reason:        clipDiagnostic(redact, invalidSelectorReason, MaxDiagnosticBytes),
			Checks:        invalidChecks,
			Recorded:      recorded,
			Disagreement:  false,
			Delivery:      deliveryCopy,
			ProfilePaused: profilePaused,
			SummaryPaused: summaryPaused,
			ClusterPaused: idx.clusterPaused,
			Disconnected:  idx.disconnected,
		}
	}

	namespaced := profile.GetKind() == "Profile"
	profileNS := profile.GetNamespace()

	if namespaced && idx.cluster.Namespace != profileNS {
		nb := redactCheck(TargetingCheck{
			Result: VerdictNoMatch,
			Kind:   "namespace",
			Ref:    idx.clusterLabel,
			Text:   fmt.Sprintf("Profile only targets clusters in %s · this cluster is in %s", profileNS, idx.cluster.Namespace),
		})
		disagreement := recorded != RecordedNotEvaluated && string(VerdictNoMatch) != string(recorded)
		return TargetExplanation{
			Ref:           idx.cluster,
			Verdict:       VerdictNoMatch,
			Reason:        nb.Text,
			Checks:        []TargetingCheck{nb},
			Recorded:      recorded,
			Disagreement:  disagreement,
			Delivery:      deliveryCopy,
			ProfilePaused: profilePaused,
			SummaryPaused: summaryPaused,
			ClusterPaused: idx.clusterPaused,
			Disconnected:  idx.disconnected,
		}
	}

	rawClusterRefs := extractClusterRefs(nestedSlice(profile.Object, "spec", "clusterRefs"))
	explicit := TargetingCheck{
		Result: VerdictNoMatch,
		Kind:   "clusterRef",
		Ref:    idx.clusterLabel,
		Text:   "No explicit reference to this cluster",
	}
	if hasEffectiveClusterRef(rawClusterRefs, namespaced, profileNS, idx.key) {
		explicit.Result = VerdictMatch
		explicit.Text = "Cluster is explicitly referenced"
	}

	selOutcome, selChecks, selEmpty := idx.evaluateValidSelectorFull(clauses)

	setKind := "ClusterSet"
	if namespaced {
		setKind = "Set"
	}
	setChecks := idx.evaluateSetRefsFull(profile, setKind, profileNS, setScopeRead)

	alreadyMatched := explicit.Result == VerdictMatch || selOutcome.Result == VerdictMatch
	if !alreadyMatched {
		for _, sc := range setChecks {
			if sc.Result == VerdictMatch {
				alreadyMatched = true
				break
			}
		}
	}
	depChecks := idx.evaluateDependentFull(profile, profileNS, siblingScopeRead, !alreadyMatched)

	paths := make([]TargetingCheck, 0, 2+len(setChecks)+len(depChecks))
	paths = append(paths, explicit)
	paths = append(paths, setChecks...)
	paths = append(paths, selOutcome)
	paths = append(paths, depChecks...)

	var decisive TargetingCheck
	found := false
	for _, p := range paths {
		if p.Result == VerdictMatch {
			decisive = p
			found = true
			break
		}
	}
	if !found {
		for _, p := range paths {
			if p.Result == VerdictUnknown {
				decisive = p
				found = true
				break
			}
		}
	}
	if !found {
		if selEmpty {
			switch {
			case len(setChecks) > 0:
				decisive = setChecks[0]
			case len(rawClusterRefs) > 0:
				decisive = explicit
			default:
				decisive = selOutcome
			}
		} else {
			decisive = selOutcome
		}
	}

	checks := make([]TargetingCheck, 0, len(selChecks)+1+len(setChecks)+len(depChecks))
	checks = append(checks, selChecks...)
	checks = append(checks, explicit)
	checks = append(checks, setChecks...)
	checks = append(checks, depChecks...)

	decisive = redactCheck(decisive)
	for i := range checks {
		checks[i] = redactCheck(checks[i])
	}

	disagreement := decisive.Result != VerdictUnknown &&
		recorded != RecordedNotEvaluated &&
		string(decisive.Result) != string(recorded)

	return TargetExplanation{
		Ref:           idx.cluster,
		Verdict:       decisive.Result,
		Reason:        decisive.Text,
		Checks:        checks,
		Recorded:      recorded,
		Disagreement:  disagreement,
		Delivery:      deliveryCopy,
		ProfilePaused: profilePaused,
		SummaryPaused: summaryPaused,
		ClusterPaused: idx.clusterPaused,
		Disconnected:  idx.disconnected,
	}
}

func explicitRefMatches(profile *unstructured.Unstructured, namespaced bool, profileNS string, key TargetKey) bool {
	raw := nestedSlice(profile.Object, "spec", "clusterRefs")
	if len(raw) == 0 {
		return false
	}
	return hasEffectiveClusterRef(extractClusterRefs(raw), namespaced, profileNS, key)
}

func hasEffectiveClusterRef(refs []ClusterRef, namespaced bool, profileNS string, key TargetKey) bool {
	for _, ref := range refs {
		if namespaced {
			ref.Namespace = profileNS
		}
		if normalizeTargetKey(ref.Key()) == key {
			return true
		}
	}
	return false
}

func hasClusterRef(refs []ClusterRef, key TargetKey) bool {
	for _, ref := range refs {
		if normalizeTargetKey(ref.Key()) == key {
			return true
		}
	}
	return false
}

func extractSelectorClauses(profile *unstructured.Unstructured) []selectorClause {
	rawSel, found, _ := unstructured.NestedFieldNoCopy(profile.Object, "spec", "clusterSelector")
	if !found || rawSel == nil {
		return nil
	}
	sel, ok := rawSel.(map[string]any)
	if !ok {
		return []selectorClause{{invalid: true}}
	}
	var clauses []selectorClause
	if rawML, hasML := sel["matchLabels"]; hasML && rawML != nil {
		ml, ok := rawML.(map[string]any)
		if !ok {
			clauses = append(clauses, selectorClause{invalid: true})
		} else if len(ml) > 0 {
			keys := make([]string, 0, len(ml))
			for k := range ml {
				keys = append(keys, k)
			}
			slices.Sort(keys)
			for _, k := range keys {
				val, ok := ml[k].(string)
				if !ok {
					clauses = append(clauses, selectorClause{key: k, operator: "In", fromMatchLabel: true, invalid: true})
					continue
				}
				clauses = append(clauses, selectorClause{key: k, operator: "In", values: []string{val}, fromMatchLabel: true})
			}
		}
	}
	if rawME, hasME := sel["matchExpressions"]; hasME && rawME != nil {
		exprs, ok := rawME.([]any)
		if !ok {
			clauses = append(clauses, selectorClause{invalid: true})
		} else {
			for _, raw := range exprs {
				m, ok := raw.(map[string]any)
				if !ok {
					clauses = append(clauses, selectorClause{invalid: true})
					continue
				}
				invalid := false
				var key, op string
				if rawKey, hasKey := m["key"]; hasKey && rawKey != nil {
					if s, ok := rawKey.(string); ok {
						key = s
					} else {
						invalid = true
					}
				}
				if rawOp, hasOp := m["operator"]; hasOp && rawOp != nil {
					if s, ok := rawOp.(string); ok {
						op = s
					} else {
						invalid = true
					}
				}
				var values []string
				if rawVals, hasVals := m["values"]; hasVals && rawVals != nil {
					sliceVals, ok := rawVals.([]any)
					if !ok {
						invalid = true
					} else {
						values = make([]string, 0, len(sliceVals))
						for _, item := range sliceVals {
							s, ok := item.(string)
							if !ok {
								invalid = true
								break
							}
							values = append(values, s)
						}
					}
				}
				clauses = append(clauses, selectorClause{
					key:      key,
					operator: op,
					values:   values,
					invalid:  invalid,
				})
			}
		}
	}
	return clauses
}

func formatSelectorClause(c selectorClause) string {
	condition := fmt.Sprintf("Selector %s %s", c.key, c.operator)
	if len(c.values) > 0 {
		condition += fmt.Sprintf(" [%s]", strings.Join(c.values, ", "))
	}
	return condition
}

func isValidSelectorClause(c selectorClause) bool {
	if c.invalid {
		return false
	}
	var op selection.Operator
	switch c.operator {
	case "In":
		op = selection.In
	case "NotIn":
		op = selection.NotIn
	case "Exists":
		op = selection.Exists
	case "DoesNotExist":
		op = selection.DoesNotExist
	default:
		return false
	}
	if c.fromMatchLabel {
		if len(c.values) != 1 {
			return false
		}
		_, err := labels.NewRequirement(c.key, selection.Equals, c.values)
		return err == nil
	}
	_, err := labels.NewRequirement(c.key, op, c.values)
	return err == nil
}

func clauseMatchesLabels(c selectorClause, hasKey bool, val string) bool {
	switch c.operator {
	case "In":
		return hasKey && slices.Contains(c.values, val)
	case "NotIn":
		return !hasKey || !slices.Contains(c.values, val)
	case "Exists":
		return hasKey
	case "DoesNotExist":
		return !hasKey
	default:
		return false
	}
}

func (idx *clusterTargetingIndex) evaluateValidSelectorCompact(clauses []selectorClause) TargetingVerdict {
	if idx.eligibilityOutcome == VerdictNoMatch {
		return VerdictNoMatch
	}
	if idx.registration == nil {
		return VerdictUnknown
	}
	for _, c := range clauses {
		val, hasKey := idx.regLabels[c.key]
		if !clauseMatchesLabels(c, hasKey, val) {
			return VerdictNoMatch
		}
	}
	if idx.eligibilityOutcome == VerdictUnknown {
		return VerdictUnknown
	}
	return VerdictMatch
}

func (idx *clusterTargetingIndex) evaluateValidSelectorFull(clauses []selectorClause) (outcome TargetingCheck, checks []TargetingCheck, empty bool) {
	if len(clauses) == 0 {
		emptyCheck := TargetingCheck{
			Result: VerdictNoMatch,
			Kind:   "selector",
			Text:   "Empty selector matches no clusters",
		}
		return emptyCheck, []TargetingCheck{emptyCheck}, true
	}

	labelsKnown := idx.registration != nil
	conditions := make([]TargetingCheck, 0, len(clauses))
	for _, c := range clauses {
		condition := formatSelectorClause(c)
		if !labelsKnown {
			conditions = append(conditions, TargetingCheck{
				Result: VerdictUnknown,
				Kind:   "selector",
				Key:    c.key,
				Text:   condition + " · cluster labels are unreadable",
			})
			continue
		}
		val, hasKey := idx.regLabels[c.key]
		actual := fmt.Sprintf("cluster has no %s label", c.key)
		if hasKey {
			displayVal := val
			if displayVal == "" {
				displayVal = `""`
			}
			actual = fmt.Sprintf("cluster has %s=%s", c.key, displayVal)
		}
		res := VerdictNoMatch
		if clauseMatchesLabels(c, hasKey, val) {
			res = VerdictMatch
		}
		conditions = append(conditions, TargetingCheck{
			Result: res,
			Kind:   "selector",
			Key:    c.key,
			Text:   fmt.Sprintf("%s · %s", condition, actual),
		})
	}

	all := make([]TargetingCheck, 0, len(idx.eligibilityChecks)+len(conditions))
	all = append(all, idx.eligibilityChecks...)
	all = append(all, conditions...)

	for _, c := range all {
		if c.Result == VerdictNoMatch {
			return c, all, false
		}
	}
	for _, c := range idx.eligibilityChecks {
		if c.Result == VerdictUnknown {
			return c, all, false
		}
	}
	for _, c := range conditions {
		if c.Result == VerdictUnknown {
			return c, all, false
		}
	}
	return TargetingCheck{
		Result: VerdictMatch,
		Kind:   "selector",
		Text:   "Cluster matches the selector",
	}, all, false
}

func (idx *clusterTargetingIndex) evaluateSetRefsCompact(profile *unstructured.Unstructured, setKind, profileNS string, setScopeRead bool) TargetingVerdict {
	rawNames := nestedStringSlice(profile.Object, "spec", "setRefs")
	if len(rawNames) == 0 {
		return VerdictNoMatch
	}
	hasUnknown := false
	for _, name := range rawNames {
		if name == "" {
			continue
		}
		sk := setLookupKey{kind: setKind, namespace: profileNS, name: name}
		if idx.setSelected[sk] {
			return VerdictMatch
		}
		if !idx.setPresent[sk] && !setScopeRead {
			hasUnknown = true
		}
	}
	if hasUnknown {
		return VerdictUnknown
	}
	return VerdictNoMatch
}

func (idx *clusterTargetingIndex) evaluateSetRefsFull(profile *unstructured.Unstructured, setKind, profileNS string, setScopeRead bool) []TargetingCheck {
	rawNames := nestedStringSlice(profile.Object, "spec", "setRefs")
	if len(rawNames) == 0 {
		return nil
	}
	seen := make(map[string]bool, len(rawNames))
	names := make([]string, 0, len(rawNames))
	for _, name := range rawNames {
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		names = append(names, name)
	}
	if len(names) == 0 {
		return nil
	}

	checks := make([]TargetingCheck, 0, len(names))
	for _, name := range names {
		identity := fmt.Sprintf("%s %s", setKind, name)
		if profileNS != "" {
			identity = fmt.Sprintf("%s %s/%s", setKind, profileNS, name)
		}
		sk := setLookupKey{kind: setKind, namespace: profileNS, name: name}
		if !idx.setPresent[sk] {
			if setScopeRead {
				checks = append(checks, TargetingCheck{
					Result: VerdictNoMatch,
					Kind:   "setRef",
					Set:    identity,
					Text:   fmt.Sprintf("%s was not found", identity),
				})
			} else {
				checks = append(checks, TargetingCheck{
					Result: VerdictUnknown,
					Kind:   "setRef",
					Set:    identity,
					Text:   fmt.Sprintf("Radar couldn't read %s", identity),
				})
			}
			continue
		}
		if idx.setSelected[sk] {
			checks = append(checks, TargetingCheck{
				Result: VerdictMatch,
				Kind:   "setRef",
				Set:    identity,
				Text:   fmt.Sprintf("%s selected this cluster", identity),
			})
		} else {
			checks = append(checks, TargetingCheck{
				Result: VerdictNoMatch,
				Kind:   "setRef",
				Set:    identity,
				Text:   fmt.Sprintf("%s did not select this cluster", identity),
			})
		}
	}
	return checks
}

func (idx *clusterTargetingIndex) evaluateDependentCompact(profile *unstructured.Unstructured, profileNS string, siblingScopeRead bool) TargetingVerdict {
	dk := profileDepKey{kind: profile.GetKind(), namespace: profileNS, name: profile.GetName()}
	if idx.smallestDependent[dk] != "" {
		switch {
		case idx.autoDeploy == nil:
			return VerdictUnknown
		case *idx.autoDeploy:
			return VerdictMatch
		default:
			return VerdictNoMatch
		}
	}
	if !siblingScopeRead && (idx.autoDeploy == nil || *idx.autoDeploy) {
		return VerdictUnknown
	}
	return VerdictNoMatch
}

func (idx *clusterTargetingIndex) evaluateDependentFull(profile *unstructured.Unstructured, profileNS string, siblingScopeRead, couldDecide bool) []TargetingCheck {
	dk := profileDepKey{kind: profile.GetKind(), namespace: profileNS, name: profile.GetName()}
	if dependentName := idx.smallestDependent[dk]; dependentName != "" {
		var res TargetingVerdict
		var suffix string
		switch {
		case idx.autoDeploy == nil:
			res = VerdictUnknown
			suffix = "Radar couldn’t read the automatic dependency deployment setting"
		case *idx.autoDeploy:
			res = VerdictMatch
			suffix = "automatic dependency deployment is enabled"
		default:
			res = VerdictNoMatch
			suffix = "automatic dependency deployment is disabled"
		}
		return []TargetingCheck{{
			Result: res,
			Kind:   "dependsOn",
			Ref:    dependentName,
			Text:   fmt.Sprintf("%s depends on this profile and targets this cluster · %s", dependentName, suffix),
		}}
	}
	if couldDecide && !siblingScopeRead && (idx.autoDeploy == nil || *idx.autoDeploy) {
		siblingKind := "ClusterProfiles"
		if profile.GetKind() == "Profile" {
			siblingKind = fmt.Sprintf("Profiles in %s", profileNS)
		}
		return []TargetingCheck{{
			Result: VerdictUnknown,
			Kind:   "dependsOn",
			Text:   fmt.Sprintf("Radar couldn’t read all %s to check reverse dependencies", siblingKind),
		}}
	}
	return nil
}

// nonTargetingRank orders non-targeting explanations worst-surprise first:
// disagreements first, then unknown, then un-evaluated matches, then no-match.
func nonTargetingRank(e TargetExplanation) int {
	return nonTargetingRankCompact(compactTargetingOutcome{
		verdict:      e.Verdict,
		recorded:     e.Recorded,
		disagreement: e.Disagreement,
	})
}

func nonTargetingRankCompact(c compactTargetingOutcome) int {
	if c.disagreement {
		return 0
	}
	switch c.verdict {
	case VerdictUnknown:
		return 1
	case VerdictMatch:
		return 2
	default:
		return 3
	}
}

func compareNonTargetingProfile(a, b NonTargetingProfile) int {
	return cmp.Or(
		cmp.Compare(nonTargetingRank(a.Explanation), nonTargetingRank(b.Explanation)),
		cmp.Compare(a.Name, b.Name),
		cmp.Compare(a.Kind, b.Kind),
		cmp.Compare(a.Namespace, b.Namespace),
	)
}
