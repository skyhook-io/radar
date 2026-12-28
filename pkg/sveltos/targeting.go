package sveltos

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strings"

	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/resourceid"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/selection"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
)

type ReadCoverage map[string]map[string]bool

// Targeting is what explains the matches beyond the results themselves. Read holds, per resource, the namespaces that were loaded; "" is all of them.
type Targeting struct {
	Read ReadCoverage
	Sets map[resourceid.Ref]*unstructured.Unstructured
}

func selectorRequirements(u *unstructured.Unstructured) (labels.Requirements, error) {
	raw, _, err := unstructured.NestedMap(u.Object, "spec", "clusterSelector")
	if err != nil || len(raw) == 0 {
		return nil, err
	}
	var spec metav1.LabelSelector
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(raw, &spec); err != nil {
		return nil, err
	}
	selector, err := metav1.LabelSelectorAsSelector(&spec)
	if err != nil {
		return nil, err
	}
	reqs, _ := selector.Requirements()
	return reqs, nil
}

func labelGaps(reqs labels.Requirements, c *unstructured.Unstructured) []string {
	current := labels.Set(c.GetLabels())
	var gaps []string
	for _, r := range reqs {
		if r.Matches(current) {
			continue
		}
		key := r.Key()
		actual := "is missing"
		if val, ok := current[key]; ok {
			actual = "is " + cmp.Or(val, `""`)
		}
		values := r.Values().List()
		for i, value := range values {
			values[i] = cmp.Or(value, `""`)
		}
		options := strings.Join(values, " or ")
		need := "needs " + options
		switch r.Operator() {
		case selection.Exists:
			need = "must be set"
		case selection.DoesNotExist:
			need = "must not be set"
		case selection.NotIn:
			need = "must not be " + options
		}
		gaps = append(gaps, "Label "+key+" "+actual+", "+need+".")
	}
	return gaps
}

func notReady(c *unstructured.Unstructured) string {
	if c.GetDeletionTimestamp() != nil {
		return "the cluster is being deleted."
	}
	ready, _, _ := unstructured.NestedBool(c.Object, "status", "ready")
	if c.GetKind() == "Cluster" {
		condition, _ := conditions.Find(c, "ControlPlaneInitialized")
		initialized, _, _ := unstructured.NestedBool(c.Object, "status", "initialization", "controlPlaneInitialized")
		ready = initialized || condition.Status == "True"
	}
	if ready {
		return ""
	}
	return "the cluster isn’t ready."
}

type setRules struct {
	title                string
	reqs                 labels.Requirements
	invalid              bool
	listed, pool, chosen sets.Set[resourceid.Ref]
	selected             int
	limit                int64
	blocker              string
}

// A label gap outweighs everything that can clear without editing the cluster or the profile.
const labelGap = 3

func (s setRules) exclusion(ref resourceid.Ref, c *unstructured.Unstructured) string {
	if s.chosen.Has(ref) {
		return ""
	}
	switch {
	case s.blocker != "" && s.considers(ref):
		return "can’t update its selection until " + s.blocker + " is removed from the list or registered."
	case !s.considers(ref):
		return ""
	case s.limit == 0:
		return "selects no clusters because maxReplicas is 0 or missing."
	case c != nil && connectionDown(c):
		return "matches it, but skips it while its connection is down."
	case int64(s.selected) >= s.limit:
		return fmt.Sprintf("matches it, but is at its limit of %d.", s.limit)
	case c == nil:
		return ""
	default:
		return "hasn’t selected it."
	}
}

func connectionDown(c *unstructured.Unstructured) bool {
	connection, _, _ := unstructured.NestedString(c.Object, "status", "connectionStatus")
	return c.GetKind() == "SveltosCluster" && connection == "Down"
}

func (s setRules) gaps(ref resourceid.Ref, c *unstructured.Unstructured) (gaps []string, distance int) {
	switch {
	case s.invalid:
		return []string{s.title + " has an invalid selector."}, math.MaxInt
	case s.considers(ref):
		return []string{s.title + " " + s.exclusion(ref, c)}, 1
	case len(s.reqs) == 0:
		return []string{s.title + " doesn’t list this cluster."}, math.MaxInt
	}
	for _, gap := range labelGaps(s.reqs, c) {
		gaps = append(gaps, s.title+": l"+gap[1:])
	}
	distance = labelGap * len(gaps)
	if connectionDown(c) || int64(s.selected) >= s.limit {
		distance++
	}
	if notReady(c) != "" {
		return gaps, distance + 1
	}
	if len(gaps) == 0 {
		gaps = []string{s.title + " hasn’t selected it."}
	}
	return gaps, max(1, distance)
}

func (s setRules) considers(ref resourceid.Ref) bool { return s.listed.Has(ref) || s.pool.Has(ref) }

type profileRules struct {
	stop     string
	reqs     labels.Requirements
	listed   sets.Set[resourceid.Ref]
	sets     []setRules
	problems []string
	unsure   bool
	hold     string
}

func (p profileRules) scans() bool { return len(p.reqs)+len(p.sets) > 0 }

// check returns what selects the cluster now, what is in the way, and how far off the closest way in is.
func (p profileRules) check(ref resourceid.Ref, c *unstructured.Unstructured) (by, gaps []string, distance int) {
	distance = math.MaxInt
	var blocked string
	if c != nil && len(p.reqs) > 0 {
		gaps, blocked = labelGaps(p.reqs, c), notReady(c)
		distance = labelGap * len(gaps)
		if blocked != "" {
			distance++
		} else if len(gaps) == 0 {
			by = append(by, "labels")
		}
	}
	if p.listed.Has(ref) {
		by = append(by, "name")
	}
	for _, set := range p.sets {
		if set.chosen.Has(ref) {
			by = append(by, set.title)
		} else if c != nil {
			missing, away := set.gaps(ref, c)
			gaps, distance = append(gaps, missing...), min(distance, away)
			if len(set.reqs) > 0 && !set.considers(ref) {
				blocked = notReady(c)
			}
		}
	}
	if blocked != "" && len(gaps) == 0 && len(p.reqs) > 0 {
		gaps = []string{"Labels match, but " + blocked}
	} else if blocked != "" {
		gaps = append(gaps, "T"+blocked[1:])
	}
	return by, gaps, distance
}

func (p profileRules) matched(ref resourceid.Ref, c *unstructured.Unstructured, required []string) (string, bool) {
	by, gaps, _ := p.check(ref, c)
	switch last := len(by) - 1; {
	case p.stop != "":
		return p.stop, false
	case last >= 0 && len(p.listed)+len(p.sets) == 0:
		return "", false
	case last > 0:
		return "Matched by " + strings.Join(by[:last], ", ") + " and " + by[last] + ".", false
	case last == 0:
		return "Matched by " + by[0] + ".", false
	case len(required) > 0:
		return "Required by " + strings.Join(required, ", ") + ".", false
	case c == nil || p.unsure:
		return "", false
	}
	return strings.Join(append([]string{"No longer matches, but Sveltos hasn’t removed it."}, gaps...), " "), true
}

func (p profileRules) missing(ref resourceid.Ref, c *unstructured.Unstructured, required []string) (string, int, bool) {
	by, gaps, distance := p.check(ref, c)
	switch gaps = append(gaps, p.problems...); {
	case p.stop != "":
		return p.stop, math.MaxInt, false
	case len(by) > 0:
		gaps, distance = []string{"Matches now, but Sveltos hasn’t added it."}, 0
		if ref.Kind == "Cluster" && by[0] == "labels" {
			gaps = append(gaps, "Sveltos may require an onboarding annotation.")
		}
	case len(required) > 0:
		gaps, distance = []string{"Required by " + strings.Join(required, ", ") + ", but Sveltos hasn’t added it."}, 0
		if p.hold == "" {
			gaps = append(gaps, "Automatic dependency deployment may be off.")
		}
	case len(gaps) > 0:
		return strings.Join(gaps, " "), distance, false
	case len(p.listed) > 0:
		return "This cluster isn’t listed.", distance, false
	default:
		return "This profile selects no clusters by itself.", distance, false
	}
	if p.hold != "" {
		gaps = append(gaps, p.hold)
	}
	return strings.Join(gaps, " "), distance, len(by) > 0
}

func (coverage ReadCoverage) allProfiles(ns string) bool {
	return coverage.readable("ClusterProfile", "") && coverage.readable("Profile", ns)
}

func (coverage ReadCoverage) readable(kind, ns string) bool {
	read := coverage[strings.ToLower(kind)+"s"]
	return read[""] || read[ns]
}

func parseSet(set *unstructured.Unstructured) setRules {
	reqs, err := selectorRequirements(set)
	limit, _, _ := unstructured.NestedInt64(set.Object, "spec", "maxReplicas")
	// Selector and explicit matches can occupy two slots for the same cluster.
	chosen, selected := clusterRefs(set, "status", "selectedClusterRefs")
	return setRules{title: set.GetKind() + " " + set.GetName(), reqs: reqs, invalid: err != nil, limit: limit, listed: clusterSet(set, "spec", "clusterRefs"),
		pool: clusterSet(set, "status", "matchingClusterRefs"), chosen: chosen, selected: selected}
}

func (t Targeting) parseSets(clusters map[resourceid.Ref]*unstructured.Unstructured) map[resourceid.Ref]setRules {
	out := map[resourceid.Ref]setRules{}
	for key, set := range t.Sets {
		out[key] = parseSet(set).withCoverage(clusters, t.Read)
	}
	return out
}

func (t Targeting) rules(p *unstructured.Unstructured, parsed map[resourceid.Ref]setRules) profileRules {
	reqs, err := selectorRequirements(p)
	if p.GetDeletionTimestamp() != nil {
		return profileRules{stop: "The profile is being deleted."}
	} else if err != nil {
		return profileRules{stop: "The cluster selector isn’t valid, so Sveltos can’t evaluate this profile. Check its labels, operators and values."}
	}
	ns, kind := p.GetNamespace(), "ClusterSet"
	if ns != "" {
		kind = "Set"
	}
	out := profileRules{reqs: reqs, listed: clusterSet(p, "spec", "clusterRefs"), hold: profileHold(p), unsure: !t.Read.readable(p.GetKind(), ns)}
	names, _, _ := unstructured.NestedStringSlice(p.Object, "spec", "setRefs")
	for _, name := range names {
		if set, ok := parsed[resourceid.NewRef(ClusterGroup, kind, ns, name)]; ok {
			out.sets = append(out.sets, set)
		} else if t.Read.readable(kind, ns) {
			out.problems = append(out.problems, kind+" "+name+" doesn’t exist.")
		} else {
			out.problems, out.unsure = append(out.problems, "Radar can’t read "+kind+" "+name+"."), true
		}
	}
	return out
}

// dependents names the profiles that pull a match in: per cluster on a profile's page, per profile on a cluster's.
func dependents(page resourceid.Ref, profiles map[types.UID]*unstructured.Unstructured) map[resourceid.Ref][]string {
	out := map[resourceid.Ref][]string{}
	for _, d := range profiles {
		names, _, _ := unstructured.NestedStringSlice(d.Object, "spec", "dependsOn")
		if len(names) == 0 {
			continue
		}
		matches, title := clusterSet(d, "status", "matchingClusters"), d.GetKind()+" "+d.GetName()
		for _, name := range names {
			owner := resourceid.NewRef(ConfigGroup, d.GetKind(), d.GetNamespace(), name)
			if matches.Has(page) {
				out[owner] = append(out[owner], title)
			} else if owner == page {
				for ref := range matches {
					out[ref] = append(out[ref], title)
				}
			}
		}
	}
	for _, titles := range out {
		slices.Sort(titles)
	}
	return out
}

// Explain adds to a profile's or a SveltosCluster's results why each match is there and what keeps the others out.
func (t Targeting) Explain(out *Results, page *unstructured.Unstructured, profiles map[types.UID]*unstructured.Unstructured, clusters map[resourceid.Ref]*unstructured.Unstructured) {
	ns := page.GetNamespace()
	pageRef := resourceid.NewRef(resourceid.GroupFromAPIVersion(page.GetAPIVersion()), page.GetKind(), ns, page.GetName())
	parsed, required := t.parseSets(clusters), dependents(pageRef, profiles)
	shown := map[resourceid.Ref][]*Result{}
	for i := range out.Rows {
		if row := &out.Rows[i]; row.State != "No access" {
			shown[row.Target] = append(shown[row.Target], row)
		}
	}
	explain := func(rules profileRules, target, ref resourceid.Ref, c *unstructured.Unstructured) {
		rows := shown[target]
		reason, distance := "", 0
		var leaving, joining bool
		if len(rows) > 0 && !rows[0].OutsideMatch {
			reason, leaving = rules.matched(ref, c, required[target])
		} else if reason, distance, joining = rules.missing(ref, c, required[target]); len(rows) == 0 {
			out.NotMatching = append(out.NotMatching, NonMatch{target, reason, distance})
		}
		if preview := out.Resume; preview != nil && c != nil && !pausedTarget(c) {
			if leaving {
				preview.Leaving = append(preview.Leaving, LeavingCluster{Ref: ref})
			}
			if joining {
				preview.Joining = append(preview.Joining, ref)
			}
		}
		for _, row := range rows {
			row.MatchReason = reason
		}
	}
	if IsManagedCluster(page) {
		for _, p := range profiles {
			explain(t.rules(p, parsed), resourceid.NewRef(ConfigGroup, p.GetKind(), p.GetNamespace(), p.GetName()), pageRef, page)
		}
		if !t.Read.allProfiles(ns) {
			out.MatchNotes = []string{"Radar couldn’t check all profiles."}
		}
	} else {
		rules := t.rules(page, parsed)
		if out.Resume != nil {
			out.Resume.MatchesIncomplete = rules.unsure || rules.stop != "" || len(rules.problems) > 0
		}
		if rules.stop != "" {
			out.MatchNotes = []string{rules.stop}
			return
		}
		if out.MatchNotes = rules.problems; rules.scans() {
			rules.problems = nil
		}
		if !rules.scans() && len(out.MatchNotes)+len(rules.listed)+len(out.Rows) == 0 {
			out.MatchNotes = []string{"This profile has no cluster selector, sets or listed clusters."}
		}
		if ns != "" {
			out.MatchNotes = append(out.MatchNotes, "A Profile only reaches clusters in its own namespace ("+ns+").")
		}
		if rules.scans() && (!t.Read.readable("SveltosCluster", ns) || t.Read["clusters"] != nil && !t.Read.readable("Cluster", ns)) {
			if out.Resume != nil {
				out.Resume.MatchesIncomplete = true
			}
			out.MatchNotes = append(out.MatchNotes, "Radar couldn’t check all clusters.")
		}
		if out.Resume != nil {
			for ref := range rules.listed {
				if clusters[ref] == nil && !t.Read.readable(ref.Kind, ref.Namespace) {
					out.Resume.MatchesIncomplete = true
				}
			}
			for _, row := range out.Rows {
				if !row.OutsideMatch && clusters[row.Target] == nil && !t.Read.readable(row.Target.Kind, row.Target.Namespace) {
					out.Resume.MatchesIncomplete = true
				}
			}
		}
		for ref, c := range clusters {
			if rules.scans() || rules.listed.Has(ref) || len(shown[ref])+len(required[ref]) > 0 {
				explain(rules, ref, ref, c)
			}
		}
		for ref, rows := range shown {
			if clusters[ref] != nil || rows[0].OutsideMatch || !t.Read.readable(ref.Kind, ref.Namespace) {
				continue
			}
			explain(rules, ref, ref, nil)
			for _, row := range rows {
				if row.State == "Pending" && rules.listed.Has(ref) {
					row.Reason = "No " + ref.Kind + " with this name in " + ref.Namespace + "."
				}
			}
		}
	}
	if preview := out.Resume; preview != nil {
		slices.SortFunc(preview.Leaving, func(a, b LeavingCluster) int { return compareClusters(a.Ref, b.Ref) })
		slices.SortFunc(preview.Joining, compareClusters)
	}
	slices.SortFunc(out.NotMatching, func(a, b NonMatch) int {
		return cmp.Or(cmp.Compare(a.distance, b.distance), cmp.Compare(a.Target.Name, b.Target.Name), cmp.Compare(a.Target.Namespace, b.Target.Namespace), cmp.Compare(a.Target.Kind, b.Target.Kind))
	})
}
