package server

// The outside-changes endpoint lists, for a Flux Kustomization or
// HelmRelease, which fields of the objects it manages were last written by a
// person's tool (kubectl, Lens, Radar…) rather than by Flux. The evidence is
// metadata.managedFields, which Radar's caches strip, so the members are
// listed live, as the caller, by the root's Flux labels. Only manager names,
// times, field paths and an allowlist of scalar values leave the server, and
// Secrets are never listed: a LIST would return their data.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/connectionruntime"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/gitops"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/metadata"

	"github.com/skyhook-io/radar/pkg/gitops/fieldwriters"
	gitopsinsights "github.com/skyhook-io/radar/pkg/gitops/insights"
	gitopstree "github.com/skyhook-io/radar/pkg/gitops/tree"
	"github.com/skyhook-io/radar/pkg/resourceid"
	"github.com/skyhook-io/radar/pkg/topology"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

const maxOutsideListGroups = 40

type outsideRef struct {
	Group     string `json:"group"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

type outsideChange struct {
	Manager   string            `json:"manager"`
	Tool      string            `json:"tool"`
	Operation string            `json:"operation"`
	Time      string            `json:"time,omitempty"`
	Paths     []string          `json:"paths"`
	MorePaths int               `json:"morePaths"`
	Values    map[string]string `json:"values,omitempty"`
	Outcome   string            `json:"outcome"`
	Harmless  bool              `json:"harmless"`
}

type outsideObject struct {
	Ref     outsideRef      `json:"ref"`
	Changes []outsideChange `json:"changes"`
}

type outsideToolCount struct {
	Tool  string `json:"tool"`
	Count int    `json:"count"`
}

type outsideOtherWriter struct {
	Manager string `json:"manager"`
	Objects int    `json:"objects"`
}

type outsideDenied struct {
	Resource  string `json:"resource"`
	Namespace string `json:"namespace"`
	// By says whose access was refused: "user", or "radar" for Radar's own
	// identity (no sign-in) or its impersonation ceiling. Empty on a failure.
	By string `json:"by,omitempty"`
}

type outsideCoverage struct {
	Listed int             `json:"listed"`
	Denied []outsideDenied `json:"denied,omitempty"`
	// Failed: the LIST errored for a reason other than RBAC (removed CRD,
	// server error, timeout).
	Failed     []outsideDenied `json:"failed,omitempty"`
	Skipped    []string        `json:"skipped,omitempty"`
	NotChecked []string        `json:"notChecked,omitempty"`
	// LabelScan: Radar can't read an inventory in the release's status, so a
	// fixed set of common kinds was listed by Flux's labels; other kinds
	// weren't checked.
	LabelScan bool `json:"labelScan,omitempty"`
	// NoInventory: Radar can't read a Kustomization's status.inventory (Flux
	// records one once an apply succeeds), so its members are unknown.
	NoInventory bool `json:"noInventory,omitempty"`
	// Remote: the root applies to another cluster (spec.kubeConfig), whose
	// objects Radar doesn't read.
	Remote    bool `json:"remote,omitempty"`
	Truncated bool `json:"truncated,omitempty"`
	// Unlisted: tree members a LIST on Flux's labels didn't return (the labels
	// were removed, or the object is gone), so their fields weren't checked.
	Unlisted     []outsideRef `json:"unlisted,omitempty"`
	UnlistedMore int          `json:"unlistedMore,omitempty"`
	// HiddenMembers: the tree left out members the caller may not read.
	HiddenMembers bool `json:"hiddenMembers,omitempty"`
	// OutsidePin names the members' namespaces --namespace-scope excludes.
	OutsidePin []string `json:"outsidePin,omitempty"`
}

const maxOutsideUnlisted = 20

type outsidePolicy struct {
	Tool           string `json:"tool"`
	DriftDetection string `json:"driftDetection,omitempty"`
	Suspended      bool   `json:"suspended"`
	Interval       string `json:"interval,omitempty"`
}

type outsideChangesResponse struct {
	Root         outsideRef                    `json:"root"`
	Policy       *outsidePolicy                `json:"policy,omitempty"`
	Count        int                           `json:"count"`
	Objects      []outsideObject               `json:"objects"`
	Harmless     []outsideToolCount            `json:"harmless"`
	OtherWriters []outsideOtherWriter          `json:"otherWriters"`
	DriftEvents  []gitopsinsights.EventSummary `json:"driftEvents"`
	Coverage     outsideCoverage               `json:"coverage"`
}

// classifyOutsideObject reads one member's managedFields. Status writes are
// controllers'; a scale write records spec.replicas on the object and is
// classified by its manager, so kubectl scale counts and an HPA doesn't.
// obj may carry metadata only: full, when set, fetches the whole object the
// first time a drift-ignore rule or an allowlisted value needs its content,
// and returns nil when it can't be read.
func classifyOutsideObject(obj *unstructured.Unstructured, owner *topology.ResourceRef, ownerObj *unstructured.Unstructured, full func() *unstructured.Unstructured) (out outsideObject, harmless []string, otherManagers []string) {
	group := resourceid.GroupFromAPIVersion(obj.GetAPIVersion())
	out.Ref = outsideRef{Group: group, Kind: obj.GetKind(), Namespace: obj.GetNamespace(), Name: obj.GetName()}
	ref := writeEvidenceRef{Kind: obj.GetKind(), Group: group, Namespace: obj.GetNamespace(), Name: obj.GetName()}
	owners := ownerManagers(owner)
	entries := obj.GetManagedFields()
	classes := make([]fieldwriters.Class, len(entries))
	anyHand := false
	for i, mf := range entries {
		if mf.Subresource == "status" {
			continue
		}
		classes[i] = fieldwriters.Classify(mf.Manager, owners, radarWriteManagers)
		switch classes[i] {
		case fieldwriters.ClassOther:
			otherManagers = append(otherManagers, mf.Manager)
		case fieldwriters.ClassHand:
			anyHand = true
		}
	}
	if !anyHand {
		return out, nil, otherManagers
	}
	var policy *gitOpsWritePolicy
	if ownerObj != nil {
		policy = readGitOpsWritePolicy(owner, ownerObj, obj)
	}
	content := obj
	loaded := full == nil
	contentFor := func() *unstructured.Unstructured {
		if !loaded {
			loaded = true
			content = full()
		}
		return content
	}
	rules := fluxIgnoreRulesFor(owner, ownerObj, ref, obj.GroupVersionKind().Version)
	entryPaths := make([][]string, len(entries))
	for i, mf := range entries {
		if mf.FieldsV1 != nil {
			entryPaths[i], _ = fieldwriters.LeafPaths(mf.FieldsV1.Raw)
		}
	}
	for i, mf := range entries {
		if classes[i] != fieldwriters.ClassHand {
			continue
		}
		entryPaths[i] = pathsFluxDoesNotOwn(entries, classes, i)
		kept, labels := fieldwriters.SplitHarmless(ownedValuePaths(entryPaths, i))
		harmless = append(harmless, labels...)
		if len(kept) == 0 {
			continue
		}
		// Each path is checked against the drift-ignore rules before the display
		// cap, and covered paths get their own row: one entry can mix both.
		var covered, uncovered, unread []string
		for _, p := range kept {
			ignored, known := false, true
			if policy != nil {
				ignored, known = pathIgnored(policy, rules, contentFor, p)
			}
			switch {
			case !known:
				unread = append(unread, p)
			case ignored:
				covered = append(covered, p)
			default:
				uncovered = append(uncovered, p)
			}
		}
		for _, group := range []struct {
			paths  []string
			ignore string
		}{{uncovered, ""}, {covered, "effective"}, {unread, "unread"}} {
			if len(group.paths) == 0 {
				continue
			}
			change := outsideChange{Manager: mf.Manager, Tool: fieldwriters.ToolName(mf.Manager, radarWriteManagers), Operation: string(mf.Operation), Outcome: outsideOutcome(policy, group.ignore)}
			if mf.Time != nil {
				change.Time = mf.Time.UTC().Format(time.RFC3339)
			}
			shown := group.paths
			if len(shown) > fieldwriters.MaxPaths {
				change.MorePaths = len(shown) - fieldwriters.MaxPaths
				shown = shown[:fieldwriters.MaxPaths]
			}
			change.Paths = shown
			for _, p := range shown {
				if !outsideValuePath(p) {
					continue
				}
				if c := contentFor(); c != nil {
					if v, ok := outsideValue(c.Object, p); ok {
						if change.Values == nil {
							change.Values = map[string]string{}
						}
						change.Values[p] = v
					}
				}
			}
			out.Changes = append(out.Changes, change)
		}
	}
	return out, harmless, otherManagers
}

// pathsFluxDoesNotOwn lists the paths of a hand entry the root's controller
// doesn't own too. A write that changes a value takes it from every other
// manager, so a field both own holds the value Flux applied: the edit has
// since been made in the source as well. Paths are comparable only within one
// API version.
func pathsFluxDoesNotOwn(entries []metav1.ManagedFieldsEntry, classes []fieldwriters.Class, hand int) []string {
	if entries[hand].FieldsV1 == nil {
		return nil
	}
	raw := entries[hand].FieldsV1.Raw
	for i, mf := range entries {
		if classes[i] != fieldwriters.ClassOwner || mf.FieldsV1 == nil || mf.APIVersion != entries[hand].APIVersion {
			continue
		}
		if rest, err := fieldwriters.Without(raw, mf.FieldsV1.Raw); err == nil {
			raw = rest
		}
	}
	paths, _ := fieldwriters.LeafPaths(raw)
	return paths
}

// pathIgnored is ignoreRuleFor's Flux answer for one path, with the rules
// already matched to the object. Rules name JSON pointers, which resolve
// against the object's content; known is false when Radar can't tell: the
// object can't be read, the path is too deep to parse, or only a rule whose
// target isn't decided covers it. A live IfNotPresent annotation covers
// nothing: Flux reads it from the desired manifest.
func pathIgnored(policy *gitOpsWritePolicy, rules fluxIgnoreRules, content func() *unstructured.Unstructured, path string) (ignored, known bool) {
	if policy.ObjectReconcile == "ignore" {
		return true, true
	}
	if !rules.helm || len(rules.paths)+len(rules.undecided) == 0 {
		return false, true
	}
	segs, err := parseWriteFieldPath(path)
	if err != nil {
		return false, false
	}
	c := content()
	if c == nil {
		return false, false
	}
	sets := pointerTokenSets(c.Object, segs)
	covered := make([]bool, len(sets))
	markCovered(rules.paths, sets, covered)
	if allCovered(covered) {
		return true, true
	}
	markCovered(rules.undecided, sets, covered)
	return false, !allCovered(covered)
}

// outsideOutcome is what the root's policy says Flux does about a hand edit.
// The UI owns the sentence for each code.
func outsideOutcome(policy *gitOpsWritePolicy, ignore string) string {
	switch {
	case policy == nil:
		return "unknown"
	case policy.Suspended != nil && *policy.Suspended:
		return "suspended"
	// The live annotation may have been added by hand, which protects nothing.
	case policy.ObjectReconcile == "if-not-present":
		return "unconfirmed"
	// helm-controller's driftDetection: disabled annotation only drops the
	// object from drift detection; upgrades still apply it. DriftDetection is
	// set only for a HelmRelease.
	case policy.ObjectReconcile != "" && policy.DriftDetection != "":
		return "excluded"
	case policy.ObjectReconcile != "":
		return "opted-out"
	case ignore == "effective":
		return "ignored"
	// An ignore rule may cover the path; Radar couldn't read the object to tell.
	case ignore == "unread":
		return "unknown"
	case policy.DriftDetection == "":
		return "may-overwrite"
	case policy.DriftDetection == "enabled":
		return "reverted"
	case policy.DriftDetection == "warn":
		return "reported"
	}
	return "stays"
}

// outsideValue returns the live value of a path only when it is a scalar
// on the allowlist: replicas, container images and resource requests and
// limits. Env values, labels, annotations and data never leave the server.
func outsideValue(obj map[string]any, path string) (string, bool) {
	if !outsideValuePath(path) {
		return "", false
	}
	segs, _ := parseWriteFieldPath(path)
	node, ok := liveNode(obj, segs)
	if !ok {
		return "", false
	}
	switch v := node.(type) {
	case string:
		return v, true
	case int64, int32, int, float64, bool:
		return fmt.Sprint(v), true
	}
	return "", false
}

func outsideValuePath(path string) bool {
	segs, err := parseWriteFieldPath(path)
	return err == nil && outsideValueAllowed(segs)
}

// outsideValueAllowed matches parsed segments, so a quoted map key such as
// annotations["team.resources.limits.note"] never passes for a resource path.
func outsideValueAllowed(segs []fieldPathSegment) bool {
	key := func(i int, names ...string) bool {
		if i < 0 || i >= len(segs) || segs[i].typ != segKey {
			return false
		}
		for _, n := range names {
			if segs[i].key == n {
				return true
			}
		}
		return false
	}
	n := len(segs)
	if n == 2 && key(0, "spec") && key(1, "replicas") {
		return true
	}
	// …containers[sel] is the anchor; everything before it must be plain keys.
	anchor := -1
	for i, seg := range segs {
		if seg.typ == segMatch && key(i-1, "containers", "initContainers") {
			anchor = i
			break
		}
		if seg.typ != segKey {
			return false
		}
	}
	if anchor < 0 {
		return false
	}
	rest := n - anchor - 1
	switch {
	case rest == 1:
		return key(anchor+1, "image")
	case rest == 3:
		return key(anchor+1, "resources") && key(anchor+2, "requests", "limits") && segs[anchor+3].typ == segKey
	}
	return false
}

// ownedValuePaths drops a path another entry owns fields inside: this entry
// then holds only the emptied container (Kubernetes keeps it after another
// manager takes over every key), which changes no value. An atomic field
// (args, a Service selector, Ingress rules) has a single owner of its whole
// value, so it stays.
func ownedValuePaths(entryPaths [][]string, self int) []string {
	var out []string
	for _, p := range entryPaths[self] {
		container := false
		for j, others := range entryPaths {
			if j == self {
				continue
			}
			for _, o := range others {
				if strings.HasPrefix(o, p+".") || strings.HasPrefix(o, p+"[") {
					container = true
					break
				}
			}
			if container {
				break
			}
		}
		if !container {
			out = append(out, p)
		}
	}
	return out
}

func liveNode(obj map[string]any, segs []fieldPathSegment) (any, bool) {
	var node any = obj
	for _, seg := range segs {
		switch seg.typ {
		case segKey:
			m, ok := node.(map[string]any)
			if !ok {
				return nil, false
			}
			node = m[seg.key]
		case segMatch:
			list, ok := node.([]any)
			if !ok {
				return nil, false
			}
			node = nil
			for _, item := range list {
				if matchesSelector(item, seg) {
					node = item
					break
				}
			}
		default:
			return nil, false
		}
	}
	return node, node != nil
}

type outsideListGroup struct {
	GVR       schema.GroupVersionResource
	Kind      string
	Namespace string
	// Members limits the LIST result to the tree's members by name; nil for a
	// label scan, where the labels are all Radar has.
	Members map[string]bool
}

// Kinds a HelmRelease without inventory is checked for, by Flux's labels.
var outsideLabelScanKinds = []struct{ Group, Kind string }{
	{"apps", "Deployment"}, {"apps", "StatefulSet"}, {"apps", "DaemonSet"}, {"", "Service"},
	{"", "ConfigMap"}, {"networking.k8s.io", "Ingress"}, {"batch", "CronJob"}, {"batch", "Job"},
	{"", "ServiceAccount"}, {"rbac.authorization.k8s.io", "Role"}, {"rbac.authorization.k8s.io", "RoleBinding"},
	{"", "PersistentVolumeClaim"},
}

// outsideListGroups turns the tree's managed members into one LIST per
// (resource, namespace). Secrets and namespaces outside conn's pin are never
// listed.
func outsideListGroups(conn *k8s.Connection, tree *gitopstree.ResourceTree, root *unstructured.Unstructured,
	resolve func(group, kind string) (schema.GroupVersionResource, bool)) (groups []outsideListGroup, cov outsideCoverage) {
	if _, remote, _ := unstructured.NestedFieldNoCopy(root.Object, "spec", "kubeConfig"); remote || (tree != nil && tree.RemoteDestination) {
		cov.Remote = true
		return nil, cov
	}
	inventoryReadable := gitops.FluxMembersReadable(root)
	index := map[string]int{}
	skipped := map[string]bool{}
	notChecked := map[string]bool{}
	outsidePin := map[string]bool{}
	add := func(group, kind, namespace, name string) {
		if group == "" && kind == "Secret" {
			skipped["secrets"] = true
			return
		}
		if outsideNamespacePin(conn, namespace) != nil {
			outsidePin[namespace] = true
			return
		}
		gvr, ok := resolve(group, kind)
		if !ok {
			notChecked[kind] = true
			return
		}
		// Listing a namespaced kind without a namespace would read every one.
		if namespace == "" {
			if res, ok := conn.Discovery().GetResourceWithGroup(kind, group); !ok || res.Namespaced {
				notChecked[kind] = true
				return
			}
		}
		key := gvr.String() + "\x00" + namespace
		i, ok := index[key]
		if !ok {
			i = len(groups)
			index[key] = i
			g := outsideListGroup{GVR: gvr, Kind: kind, Namespace: namespace}
			if name != "" {
				g.Members = map[string]bool{}
			}
			groups = append(groups, g)
		}
		if name == "" {
			groups[i].Members = nil
		} else if groups[i].Members != nil {
			groups[i].Members[name] = true
		}
	}
	if tree != nil {
		cov.HiddenMembers = tree.HiddenMembers
		for _, n := range tree.Nodes {
			if n.Role != gitopstree.RoleDeclared || n.Dependency || n.Remote || n.Data["relationship"] != nil {
				continue
			}
			add(n.Ref.Group, n.Ref.Kind, n.Ref.Namespace, n.Ref.Name)
		}
	}
	if root.GetKind() == "Kustomization" && !inventoryReadable {
		cov.NoInventory = true
	}
	if root.GetKind() == "HelmRelease" {
		// The tree reads members from status.inventory.entries; when that isn't
		// a readable list, the labels are the only way to find them.
		if !inventoryReadable {
			namespace, _, _ := unstructured.NestedString(root.Object, "spec", "targetNamespace")
			if namespace == "" {
				namespace = root.GetNamespace()
			}
			for _, k := range outsideLabelScanKinds {
				add(k.Group, k.Kind, namespace, "")
			}
			cov.LabelScan = true
		}
	}
	sort.Slice(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if a.GVR.Resource != b.GVR.Resource {
			return a.GVR.Resource < b.GVR.Resource
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.GVR.Group < b.GVR.Group
	})
	if len(groups) > maxOutsideListGroups {
		groups = groups[:maxOutsideListGroups]
		cov.Truncated = true
	}
	cov.Skipped = sortedKeys(skipped)
	cov.NotChecked = sortedKeys(notChecked)
	cov.OutsidePin = sortedKeys(outsidePin)
	return groups, cov
}

// specWrites is an object's managedFields without the status entries, which
// change all the time.
func specWrites(obj *unstructured.Unstructured) []metav1.ManagedFieldsEntry {
	return slices.DeleteFunc(obj.GetManagedFields(), func(e metav1.ManagedFieldsEntry) bool { return e.Subresource == "status" })
}

func sortedKeys(m map[string]bool) []string {
	if len(m) == 0 {
		return nil
	}
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// fluxMemberSelector selects the objects Flux labels as the root's.
func fluxMemberSelector(root *unstructured.Unstructured) string {
	prefix := "kustomize.toolkit.fluxcd.io"
	if root.GetKind() == "HelmRelease" {
		prefix = "helm.toolkit.fluxcd.io"
	}
	return fmt.Sprintf("%s/name=%s,%s/namespace=%s", prefix, root.GetName(), prefix, root.GetNamespace())
}

type outsideLimits struct {
	Lists, Objects int
	Timeout        time.Duration
}

var defaultOutsideLimits = outsideLimits{Lists: maxOutsideListGroups, Objects: 2000, Timeout: 8 * time.Second}

// outsideLister lists one resource in one namespace as metadata only: the
// evidence is in managedFields, and a page of full objects can be tens of
// megabytes.
type outsideLister func(ctx context.Context, gvr schema.GroupVersionResource, namespace string, opts metav1.ListOptions) (*metav1.PartialObjectMetadataList, error)

func metadataOutsideLister(client metadata.Interface) outsideLister {
	return func(ctx context.Context, gvr schema.GroupVersionResource, namespace string, opts metav1.ListOptions) (*metav1.PartialObjectMetadataList, error) {
		return client.Resource(gvr).Namespace(namespace).List(ctx, opts)
	}
}

// listOutsideObjects runs one LIST per group, as the caller, by the root's
// Flux labels, and hands each member to visit a page at a time. A denied
// group is recorded and skipped; hitting a bound stops the scan and marks the
// answer truncated.
func listOutsideObjects(ctx context.Context, list outsideLister, groups []outsideListGroup, selector string, limits outsideLimits, cov *outsideCoverage, visit func(context.Context, outsideListGroup, *unstructured.Unstructured)) {
	ctx, cancel := context.WithTimeout(ctx, limits.Timeout)
	defer cancel()
	received, lists := 0, 0
	for _, g := range groups {
		cont := ""
		seen := map[string]bool{}
		complete := false
		for {
			if lists >= limits.Lists || received >= limits.Objects {
				cov.Truncated = true
				return
			}
			if ctx.Err() != nil {
				cov.Truncated = true
				return
			}
			lists++
			// Ask for no more than the object budget left, so one crowded
			// namespace can't make the server send everything at once.
			page, err := list(ctx, g.GVR, g.Namespace, metav1.ListOptions{
				LabelSelector: selector, Limit: int64(limits.Objects - received), Continue: cont,
			})
			switch {
			case apierrors.IsForbidden(err):
				cov.Denied = append(cov.Denied, outsideDenied{Resource: g.GVR.Resource, Namespace: g.Namespace, By: outsideDeniedBy(ctx, err)})
			case ctx.Err() != nil:
				cov.Truncated = true
				return
			case err != nil:
				log.Printf("[gitops] Failed to list %s in %s for outside changes: %v", g.GVR.Resource, sanitizeForLog(g.Namespace), err)
				cov.Failed = append(cov.Failed, outsideDenied{Resource: g.GVR.Resource, Namespace: g.Namespace})
			}
			if err != nil {
				break
			}
			for j := range page.Items {
				item := &page.Items[j]
				if ctx.Err() != nil {
					cov.Truncated = true
					return
				}
				if received >= limits.Objects {
					cov.Truncated = true
					return
				}
				received++
				if g.Members != nil && !g.Members[item.Name] {
					continue
				}
				seen[item.Name] = true
				obj, err := outsideMetadataObject(g, item)
				if err != nil {
					log.Printf("[gitops] Failed to read the metadata of %s %s/%s for outside changes: %v", g.Kind, sanitizeForLog(item.Namespace), sanitizeForLog(item.Name), err)
					continue
				}
				cov.Listed++
				visit(ctx, g, obj)
				// A full read cut off by the time limit leaves this object's value
				// or ignore check unresolved, even when it is the last one.
				if ctx.Err() != nil {
					cov.Truncated = true
					return
				}
			}
			if cont = page.Continue; cont == "" {
				complete = true
				break
			}
		}
		if complete {
			addUnlisted(cov, g, seen)
		}
	}
}

// outsideDeniedBy: reads are impersonated only for a signed-in user, and even
// then Radar's own ceiling can refuse one the user is allowed.
func outsideDeniedBy(ctx context.Context, err error) string {
	if _, _, radar := k8s.RadarRefusal(err); radar || auth.UserFromContext(ctx) == nil {
		return "radar"
	}
	return "user"
}

// outsideMetadataObject carries a listed member's metadata in the shape the
// classifier reads. Items of a metadata list are typed PartialObjectMetadata,
// so the group's own apiVersion and kind are set.
func outsideMetadataObject(g outsideListGroup, item *metav1.PartialObjectMetadata) (*unstructured.Unstructured, error) {
	meta, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&item.ObjectMeta)
	if err != nil {
		return nil, err
	}
	obj := &unstructured.Unstructured{Object: map[string]any{"metadata": meta}}
	obj.SetAPIVersion(g.GVR.GroupVersion().String())
	obj.SetKind(g.Kind)
	return obj, nil
}

func addUnlisted(cov *outsideCoverage, g outsideListGroup, seen map[string]bool) {
	var names []string
	for name := range g.Members {
		if !seen[name] {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if len(cov.Unlisted) >= maxOutsideUnlisted {
			cov.UnlistedMore++
			continue
		}
		cov.Unlisted = append(cov.Unlisted, outsideRef{Group: g.GVR.Group, Kind: g.Kind, Namespace: g.Namespace, Name: name})
	}
}

// handleGitOpsOutsideChanges serves GET /api/gitops/outside-changes/{kind}/{namespace}/{name}
// for a Flux Kustomization or HelmRelease. Gate: the caller's namespace
// access (parseGitOpsRequest) and the per-user tree; the member LISTs are
// impersonated, so the API server enforces the caller's RBAC on each.
// Without authentication it reads with Radar's identity like every other
// read and returns only manager names, times, paths and allowlisted values.
func (s *Server) handleGitOpsOutsideChanges(w http.ResponseWriter, r *http.Request) {
	entry, err := gitops.ResolveFluxKind(chi.URLParam(r, "kind"))
	group := r.URL.Query().Get("group")
	if err != nil || (entry.Kind != "Kustomization" && entry.Kind != "HelmRelease") || (group != "" && group != entry.GVR.Group) {
		s.writeError(w, http.StatusBadRequest, "changes made outside Flux are only available for a Flux Kustomization or HelmRelease")
		return
	}
	if !s.requireConnected(w) {
		return
	}
	r = r.WithContext(k8s.CaptureConnection(r.Context()))
	set := connectionruntime.Capture(r.Context())
	conn := k8s.BoundOrCurrent(r.Context())
	req, ok := s.parseGitOpsRequest(w, r)
	if !ok {
		return
	}
	if !req.HasNamespaceAccess() {
		s.writeError(w, http.StatusForbidden, "no namespace access")
		return
	}
	tree, root, resolver, err := s.resolveGitOpsTree(r, req, set)
	if err != nil {
		s.writeGitOpsBuildError(w, req, err)
		return
	}
	owner := &topology.ResourceRef{Group: entry.GVR.Group, Kind: entry.Kind, Namespace: root.GetNamespace(), Name: root.GetName()}
	dyn := s.getDynamicClientForRequest(r)
	cfg, contextName := s.getConfigSnapshotForRequest(r)
	if dyn == nil || cfg == nil {
		s.writeError(w, http.StatusServiceUnavailable, "Kubernetes client not available for this request")
		return
	}
	meta, err := metadata.NewForConfig(cfg)
	if err != nil {
		log.Printf("[gitops] Failed to build metadata client for outside changes: %v", err)
		s.writeError(w, http.StatusServiceUnavailable, "Kubernetes client not available for this request")
		return
	}
	// No server-side cache, so a change to the caller's access applies on the
	// next request. Concurrent requests from the same identity for the same
	// root (the page open in several tabs) share one scan.
	key := contextName + "\x00" + requestCachePrincipal(r) + "\x00" + owner.Kind + "\x00" + owner.Namespace + "\x00" + owner.Name + "\x00" + r.URL.RawQuery
	ctx := context.WithoutCancel(r.Context())
	v, _, _ := s.outsideChangesFlight.Do(key, func() (any, error) {
		resp, err := buildOutsideChanges(ctx, conn, metadataOutsideLister(meta), dyn, conn.ServedGVR, tree, root, owner, resolver)
		return resp, err
	})
	s.writeJSON(w, v.(outsideChangesResponse))
}

func buildOutsideChanges(ctx context.Context, conn *k8s.Connection, list outsideLister, dyn dynamic.Interface, served func(group, kind string) (schema.GroupVersionResource, bool), tree *gitopstree.ResourceTree, root *unstructured.Unstructured, owner *topology.ResourceRef, resolver *insightsResolver) (resp outsideChangesResponse, err error) {
	if list == nil || dyn == nil {
		return outsideChangesResponse{}, errOutsideNoClient
	}
	resp = outsideChangesResponse{
		Root:         outsideRef{Group: owner.Group, Kind: owner.Kind, Namespace: owner.Namespace, Name: owner.Name},
		Objects:      []outsideObject{},
		Harmless:     []outsideToolCount{},
		OtherWriters: []outsideOtherWriter{},
		DriftEvents:  []gitopsinsights.EventSummary{},
	}
	if p := readGitOpsWritePolicy(owner, root, root); p != nil {
		resp.Policy = &outsidePolicy{Tool: p.Tool, DriftDetection: p.DriftDetection, Suspended: p.Suspended != nil && *p.Suspended, Interval: p.Interval}
	}
	groups, cov := outsideListGroups(conn, tree, root, served)
	resp.Coverage = cov
	harmless := map[string]int{}
	others := map[string]int{}
	listOutsideObjects(ctx, list, groups, fluxMemberSelector(root), defaultOutsideLimits, &resp.Coverage, func(ctx context.Context, g outsideListGroup, obj *unstructured.Unstructured) {
		full := func() *unstructured.Unstructured {
			got, err := dyn.Resource(g.GVR).Namespace(obj.GetNamespace()).Get(ctx, obj.GetName(), metav1.GetOptions{})
			if err != nil {
				if !apierrors.IsForbidden(err) && !apierrors.IsNotFound(err) && ctx.Err() == nil {
					log.Printf("[gitops] Failed to read %s %s/%s for outside changes: %v", g.Kind, sanitizeForLog(obj.GetNamespace()), sanitizeForLog(obj.GetName()), err)
				}
				return nil
			}
			// The evidence is about the object as it was listed.
			if got.GetUID() != obj.GetUID() || !reflect.DeepEqual(specWrites(got), specWrites(obj)) {
				return nil
			}
			return got
		}
		out, labels, otherManagers := classifyOutsideObject(obj, owner, root, full)
		counted := map[string]bool{}
		for _, l := range labels {
			if !counted[l] {
				counted[l] = true
				harmless[l]++
			}
		}
		seen := map[string]bool{}
		for _, m := range otherManagers {
			if !seen[m] {
				seen[m] = true
				others[m]++
			}
		}
		if len(out.Changes) > 0 {
			resp.Objects = append(resp.Objects, out)
		}
	})
	for tool, n := range harmless {
		resp.Harmless = append(resp.Harmless, outsideToolCount{Tool: tool, Count: n})
	}
	sort.Slice(resp.Harmless, func(i, j int) bool { return resp.Harmless[i].Tool < resp.Harmless[j].Tool })
	for m, n := range others {
		resp.OtherWriters = append(resp.OtherWriters, outsideOtherWriter{Manager: m, Objects: n})
	}
	sort.Slice(resp.OtherWriters, func(i, j int) bool { return resp.OtherWriters[i].Manager < resp.OtherWriters[j].Manager })
	resp.Count = len(resp.Objects)
	if resolver != nil {
		for _, ev := range resolver.RecentEvents(owner.Group, owner.Kind, owner.Namespace, owner.Name) {
			if ev.Type == "Warning" && ev.Reason == "DriftDetected" {
				resp.DriftEvents = append(resp.DriftEvents, ev)
			}
		}
	}
	return resp, nil
}

var errOutsideNoClient = errors.New("no Kubernetes client for this request")
