package sveltos

import (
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

// explainTargeting evaluates why a ClusterProfile or Profile does or does not
// target a cluster, comparing Radar's evaluation against Sveltos' recorded
// status.matchingClusters.
func explainTargeting(in targetingInput) TargetExplanation {
	cluster := in.Cluster
	if cluster.Group == "" {
		cluster.Group = normalizeTargetKey(cluster.Key()).Group
	}
	if in.Profile == nil {
		msg := clipDiagnostic(in.Redact, "Profile is unreadable", maxDiagnosticBytes)
		return TargetExplanation{
			Ref:      cluster,
			Verdict:  VerdictUnknown,
			Reason:   msg,
			Checks:   newPage([]TargetingCheck{{Result: VerdictUnknown, Kind: "profile", Text: msg}}),
			Recorded: RecordedNoMatch,
		}
	}

	profile, summary, delivery, redact := in.Profile, in.Summary, in.Delivery, in.Redact
	registration := in.Registration
	key := normalizeTargetKey(cluster.Key())
	clusterLabel := cluster.Name
	if cluster.Namespace != "" {
		clusterLabel = cluster.Namespace + "/" + cluster.Name
	}
	clusterPaused := isClusterPaused(registration)
	disconnected := isSveltosClusterObject(registration) && ReadRegistrationConnection(registration).Disconnected
	profilePaused := isPaused(profile)
	recorded := RecordedNoMatch
	if hasClusterRef(extractClusterRefs(nestedSlice(profile.Object, "status", "matchingClusters")), key) {
		recorded = RecordedMatch
	} else if profilePaused && !hasNonNilField(profile.Object, "status", "matchingClusters") {
		recorded = RecordedNotEvaluated
	}

	var deliveryCopy *TargetSummary
	if delivery != nil {
		d := *delivery
		d.Reason = clipDiagnostic(redact, d.Reason, maxDiagnosticBytes)
		deliveryCopy = &d
	}
	summaryPaused := summary != nil && isPaused(summary)

	redactCheck := func(c TargetingCheck) TargetingCheck {
		c.Text = clipDiagnostic(redact, c.Text, maxDiagnosticBytes)
		c.Key = clipDiagnostic(redact, c.Key, maxSpecStringBytes)
		c.Set = clipDiagnostic(redact, c.Set, maxSpecStringBytes)
		c.Ref = clipDiagnostic(redact, c.Ref, maxSpecStringBytes)
		return c
	}

	if profile.GetDeletionTimestamp() != nil {
		msg := clipDiagnostic(redact, terminatingProfileReason, maxDiagnosticBytes)
		return TargetExplanation{
			Ref:           cluster,
			Verdict:       VerdictNoMatch,
			Reason:        msg,
			Checks:        newPage([]TargetingCheck{{Result: VerdictNoMatch, Kind: "profile", Text: msg}}),
			Recorded:      recorded,
			Disagreement:  false,
			Delivery:      deliveryCopy,
			ProfilePaused: profilePaused,
			SummaryPaused: summaryPaused,
			ClusterPaused: clusterPaused,
			Disconnected:  disconnected,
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
			Ref:           cluster,
			Verdict:       VerdictUnknown,
			Reason:        clipDiagnostic(redact, invalidSelectorReason, maxDiagnosticBytes),
			Checks:        newPage(invalidChecks),
			Recorded:      recorded,
			Disagreement:  false,
			Delivery:      deliveryCopy,
			ProfilePaused: profilePaused,
			SummaryPaused: summaryPaused,
			ClusterPaused: clusterPaused,
			Disconnected:  disconnected,
		}
	}

	namespaced := profile.GetKind() == "Profile"
	profileNS := profile.GetNamespace()

	if namespaced && cluster.Namespace != profileNS {
		nb := redactCheck(TargetingCheck{
			Result: VerdictNoMatch,
			Kind:   "namespace",
			Ref:    clusterLabel,
			Text:   fmt.Sprintf("Profile only targets clusters in %s · this cluster is in %s", profileNS, cluster.Namespace),
		})
		disagreement := recorded != RecordedNotEvaluated && string(VerdictNoMatch) != string(recorded)
		return TargetExplanation{
			Ref:           cluster,
			Verdict:       VerdictNoMatch,
			Reason:        nb.Text,
			Checks:        newPage([]TargetingCheck{nb}),
			Recorded:      recorded,
			Disagreement:  disagreement,
			Delivery:      deliveryCopy,
			ProfilePaused: profilePaused,
			SummaryPaused: summaryPaused,
			ClusterPaused: clusterPaused,
			Disconnected:  disconnected,
		}
	}

	rawClusterRefs := extractClusterRefs(nestedSlice(profile.Object, "spec", "clusterRefs"))
	explicit := TargetingCheck{
		Result: VerdictNoMatch,
		Kind:   "clusterRef",
		Ref:    clusterLabel,
		Text:   "No explicit reference to this cluster",
	}
	if hasEffectiveClusterRef(rawClusterRefs, namespaced, profileNS, key) {
		explicit.Result = VerdictMatch
		explicit.Text = "Cluster is explicitly referenced"
	}

	selOutcome, selChecks, selEmpty := evaluateValidSelector(registration, clauses)

	setKind := "ClusterSet"
	setScopeRead := in.SetRead.ClusterComplete
	siblingScopeRead := in.SiblingProfilesRead.ClusterComplete
	if namespaced {
		setKind = "Set"
		setScopeRead = in.SetRead.coversNamespace(profileNS)
		siblingScopeRead = in.SiblingProfilesRead.coversNamespace(profileNS)
	}
	setChecks := evaluateSetRefs(profile, in.Sets, key, setKind, setScopeRead)

	alreadyMatched := explicit.Result == VerdictMatch || selOutcome.Result == VerdictMatch
	if !alreadyMatched {
		for _, sc := range setChecks {
			if sc.Result == VerdictMatch {
				alreadyMatched = true
				break
			}
		}
	}
	depChecks := evaluateDependent(profile, in.RelatedProfiles, key, siblingScopeRead, !alreadyMatched)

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

	if disagreement && decisive.Result == VerdictMatch && recorded == RecordedNoMatch {
		if decisive.Kind == "selector" && isCAPIClusterObject(registration) {
			checks = append(checks, redactCheck(TargetingCheck{
				Result: VerdictUnknown,
				Kind:   "eligibility",
				Text:   "If addon-controller runs with --capi-onboard-annotation, this Cluster API cluster may lack that annotation",
			}))
		}
		if decisive.Kind == "dependsOn" {
			checks = append(checks, redactCheck(TargetingCheck{
				Result: VerdictUnknown,
				Kind:   "dependsOn",
				Text:   "If addon-controller runs with --auto-deploy-dependencies=false, dependencies are not auto-targeted",
			}))
		}
	}

	return TargetExplanation{
		Ref:           cluster,
		Verdict:       decisive.Result,
		Reason:        decisive.Text,
		Checks:        newPage(checks),
		Recorded:      recorded,
		Disagreement:  disagreement,
		Delivery:      deliveryCopy,
		ProfilePaused: profilePaused,
		SummaryPaused: summaryPaused,
		ClusterPaused: clusterPaused,
		Disconnected:  disconnected,
	}
}

func hasEffectiveClusterRef(refs []Ref, namespaced bool, profileNS string, key TargetKey) bool {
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

func hasClusterRef(refs []Ref, key TargetKey) bool {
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

func evaluateValidSelector(registration *unstructured.Unstructured, clauses []selectorClause) (outcome TargetingCheck, checks []TargetingCheck, empty bool) {
	if len(clauses) == 0 {
		emptyCheck := TargetingCheck{
			Result: VerdictNoMatch,
			Kind:   "selector",
			Text:   "Empty selector matches no clusters",
		}
		return emptyCheck, []TargetingCheck{emptyCheck}, true
	}

	var labels map[string]string
	if registration != nil {
		labels = registration.GetLabels()
	}
	conditions := make([]TargetingCheck, 0, len(clauses))
	for _, c := range clauses {
		condition := formatSelectorClause(c)
		if registration == nil {
			conditions = append(conditions, TargetingCheck{
				Result: VerdictUnknown,
				Kind:   "selector",
				Key:    c.key,
				Text:   condition + " · cluster labels are unreadable",
			})
			continue
		}
		val, hasKey := labels[c.key]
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

	verdict, text := registrationSelectorEligibility(registration)
	all := append([]TargetingCheck{{Result: verdict, Kind: "eligibility", Text: text}}, conditions...)
	for _, c := range all {
		if c.Result == VerdictNoMatch {
			return c, all, false
		}
	}
	for _, c := range all {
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

func evaluateSetRefs(profile *unstructured.Unstructured, sets []*unstructured.Unstructured, key TargetKey, setKind string, setScopeRead bool) []TargetingCheck {
	profileNS := profile.GetNamespace()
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

	// Scan only sets named by this profile. Multiple observations of one
	// set count as selected if any of them recorded the target.
	present := make(map[string]bool)
	selected := make(map[string]bool)
	for _, set := range sets {
		if set == nil || set.GetKind() != setKind || set.GetNamespace() != profileNS ||
			resourceid.GroupFromAPIVersion(set.GetAPIVersion()) != ClusterGroup || !seen[set.GetName()] {
			continue
		}
		name := set.GetName()
		present[name] = true
		if !selected[name] {
			selected[name] = hasClusterRef(extractClusterRefs(nestedSlice(set.Object, "status", "selectedClusterRefs")), key)
		}
	}

	checks := make([]TargetingCheck, 0, len(names))
	for _, name := range names {
		identity := fmt.Sprintf("%s %s", setKind, name)
		if profileNS != "" {
			identity = fmt.Sprintf("%s %s/%s", setKind, profileNS, name)
		}
		if !present[name] {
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
		if selected[name] {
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

func evaluateDependent(profile *unstructured.Unstructured, related []*unstructured.Unstructured, key TargetKey, siblingScopeRead, couldDecide bool) []TargetingCheck {
	profileNS := profile.GetNamespace()
	var dependentName string
	for _, other := range related {
		if !isProfileObject(other) || other.GetKind() != profile.GetKind() || other.GetNamespace() != profileNS {
			continue
		}
		name := other.GetName()
		if name == "" || name == profile.GetName() || (dependentName != "" && name >= dependentName) ||
			profile.GetName() == "" || !slices.Contains(nestedStringSlice(other.Object, "spec", "dependsOn"), profile.GetName()) {
			continue
		}
		if hasClusterRef(extractClusterRefs(nestedSlice(other.Object, "status", "matchingClusters")), key) {
			dependentName = name
		}
	}
	if dependentName != "" {
		return []TargetingCheck{{
			Result: VerdictMatch,
			Kind:   "dependsOn",
			Ref:    dependentName,
			Text:   fmt.Sprintf("%s depends on this profile and targets this cluster · automatic dependency deployment is enabled by default", dependentName),
		}}
	}
	if couldDecide && !siblingScopeRead {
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
