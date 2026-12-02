package mcp

import (
	"context"
	"strings"

	"k8s.io/apimachinery/pkg/types"

	"github.com/skyhook-io/radar/internal/images"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/internal/server"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/imagesource"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

const (
	mcpRunningCodeMaxEntries = 10

	runningCodeStateNotRead               = "not_read"
	runningCodeStateUnknown               = "unknown"
	runningCodeTagOnly                    = "tag_only"
	runningCodeMore                       = "get_resource include=source"
	runningCodeScopeOwningWorkloadCohorts = "owning_workload_cohorts"
)

// mcpRunningCode is get_resource's default, cache-only summary of the commits
// a workload's containers run. include=source carries the full evidence.
type mcpRunningCode struct {
	// Scope is set when runningCode describes an owning workload's cohorts
	// rather than only the target object (as when diagnose targets a Pod).
	Scope string `json:"scope,omitempty"`
	// Workload names the workload described when it is not the object read,
	// as when diagnose is pointed at one of its Pods.
	Workload   *resourceid.Ref       `json:"workload,omitempty"`
	Containers []mcpRunningCodeEntry `json:"containers"`
	Omitted    int                   `json:"omitted,omitempty"`
	More       string                `json:"more"`
}

func runningCodeMoreHint(ref resourceid.Ref) string {
	if ref.Kind == "" || ref.Name == "" {
		return runningCodeMore
	}
	var b strings.Builder
	b.WriteString("get_resource kind=")
	b.WriteString(ref.Kind)
	if ref.Group != "" && ref.Group != "apps" && ref.Group != "batch" {
		b.WriteString(" group=")
		b.WriteString(ref.Group)
	}
	if ref.Namespace != "" {
		b.WriteString(" namespace=")
		b.WriteString(ref.Namespace)
	}
	b.WriteString(" name=")
	b.WriteString(ref.Name)
	b.WriteString(" include=source")
	return b.String()
}

const (
	runningCodeReasonProvenanceUnreadable = "provenance_unreadable"
	runningCodeReasonNoCommitRecorded     = "no_commit_recorded"
)

type mcpRunningCodeEntry struct {
	Name string `json:"name"`
	// Repo is present only when the repository fact is not suspect.
	Repo string `json:"repo,omitempty"`
	// Commit is present only for a revision with no suspect code.
	Commit     string               `json:"commit,omitempty"`
	From       imagesource.Origin   `json:"from,omitempty"`
	Unverified *mcpUnverifiedCommit `json:"unverified,omitempty"`
	State      string               `json:"state,omitempty"`
	Reason     string               `json:"reason,omitempty"`
	// Pods is set only when one container runs more than one distinct answer,
	// as mid-rollout.
	Pods int `json:"pods,omitempty"`
	// Newest marks, among those answers, the one whose Pods started most
	// recently: the version a rollout is moving to (or back to).
	Newest bool `json:"newest,omitempty"`
	// Since is when this answer's image started running (RFC3339), from the
	// change Radar recorded or the Deployment ReplicaSet that runs it.
	Since string `json:"since,omitempty"`
	// SetBy is the field manager that owns the container's image in the
	// workload's template now.
	SetBy string `json:"setBy,omitempty"`
}

type mcpUnverifiedCommit struct {
	Value  string `json:"value"`
	Reason string `json:"reason"`
}

// mcpConfigRevision is the GitOps manager's last recorded deployment of its
// config source. It says nothing about the code the containers run.
type mcpConfigRevision struct {
	Manager  resourceid.Ref `json:"manager"`
	Revision string         `json:"revision"`
}

func compactCommit(rev string) string {
	if short := shortCommitRevision(rev); short != "" {
		return short
	}
	return rev
}

func compactRepo(repo string) string {
	if _, rest, ok := strings.Cut(repo, "://"); ok {
		return rest
	}
	return repo
}

func runningCodeEntry(img images.ImageSource) mcpRunningCodeEntry {
	e := mcpRunningCodeEntry{Name: img.Container, Since: img.RunningSince}
	ev := img.Source
	if ev.Repository != nil && ev.Repository.Suspect == "" {
		e.Repo = compactRepo(ev.Repository.Value)
	}
	switch {
	case ev.Revision != nil && ev.Revision.Suspect == "":
		e.Commit = compactCommit(ev.Revision.Value)
		e.From = ev.Revision.Origin
	case ev.Revision != nil:
		e.Unverified = &mcpUnverifiedCommit{Value: compactCommit(ev.Revision.Value), Reason: ev.Revision.Suspect}
	case img.Unknown != nil && img.Unknown.Reason == images.SourceUnknownNotRead:
		e.State = runningCodeStateNotRead
	case ev.RevisionCandidate != nil:
		e.Unverified = &mcpUnverifiedCommit{Value: compactCommit(ev.RevisionCandidate.Value), Reason: runningCodeTagOnly}
		switch {
		case img.Unknown != nil && img.Unknown.Reason != "" && img.Unknown.Reason != images.SourceUnknownNoMetadata:
			e.State = runningCodeStateUnknown
			e.Reason = img.Unknown.Reason
		case img.Provenance == images.ProvenanceUnreadable:
			e.State = runningCodeStateUnknown
			e.Reason = runningCodeReasonProvenanceUnreadable
		}
	default:
		e.State = runningCodeStateUnknown
		switch {
		case img.Unknown != nil:
			e.Reason = img.Unknown.Reason
		case img.Provenance == images.ProvenanceUnreadable:
			// The image named a repository but its build provenance couldn't be
			// read, so a commit may exist that Radar didn't see.
			e.Reason = runningCodeReasonProvenanceUnreadable
		case ev.Repository != nil:
			e.Reason = runningCodeReasonNoCommitRecorded
		default:
			e.Reason = images.SourceUnknownNoMetadata
		}
	}
	return e
}

// sameRunningCodeEntry compares by value: Unverified is a pointer, so ==
// would never merge the same unverified answer seen on two platforms. Since
// is not part of the answer; merged rows keep it only when they agree.
func sameRunningCodeEntry(a, b mcpRunningCodeEntry) bool {
	ua, ub := a.Unverified, b.Unverified
	a.Unverified, b.Unverified = nil, nil
	a.Since, b.Since = "", ""
	if a != b || (ua == nil) != (ub == nil) {
		return false
	}
	return ua == nil || *ua == *ub
}

func imageMatchesTemplate(img images.ImageSource, tmplImg string) bool {
	tmplImg = strings.TrimSpace(tmplImg)
	if tmplImg == "" {
		return false
	}
	if strings.TrimSpace(img.Image) == tmplImg {
		return true
	}
	return strings.Contains(tmplImg, "@") && img.Digest != "" && k8s.SameImageDigest(tmplImg, img.Digest)
}

// projectMCPRunningCode keeps the containers that run for the workload's
// lifetime (regular and sidecar); init and ephemeral containers stay in
// include=source.
func projectMCPRunningCode(resp *server.WorkloadSourceResponse) *mcpRunningCode {
	type slot struct {
		entry           mcpRunningCodeEntry
		pods            int
		newest          string
		matchesTemplate bool
	}
	var order []string
	byName := map[string][]*slot{}
	for _, img := range resp.Images {
		if img.Kind != images.ContainerKindContainer && img.Kind != images.ContainerKindSidecar {
			continue
		}
		e := runningCodeEntry(img)
		matches := imageMatchesTemplate(img, resp.TemplateImages[e.Name])
		slots, seen := byName[e.Name]
		if !seen {
			order = append(order, e.Name)
		}
		merged := false
		for _, s := range slots {
			if sameRunningCodeEntry(s.entry, e) {
				if s.entry.Since != e.Since {
					s.entry.Since = ""
				}
				s.pods += img.Pods
				s.newest = max(s.newest, img.NewestPodAt)
				s.matchesTemplate = s.matchesTemplate || matches
				merged = true
				break
			}
		}
		if !merged {
			byName[e.Name] = append(slots, &slot{entry: e, pods: img.Pods, newest: img.NewestPodAt, matchesTemplate: matches})
		}
	}

	out := &mcpRunningCode{Containers: []mcpRunningCodeEntry{}, More: runningCodeMoreHint(resp.Workload)}
	for _, name := range order {
		slots := byName[name]
		// Pod start times are UTC RFC3339, so they compare as strings. A tie
		// or a missing time marks nothing.
		newest := ""
		ties := 0
		allTimed := true
		matchedSlots := 0
		for _, s := range slots {
			if s.matchesTemplate {
				matchedSlots++
			}
			if s.newest == "" {
				allTimed = false
				continue
			}
			switch {
			case s.newest > newest:
				newest, ties = s.newest, 1
			case s.newest == newest:
				ties++
			}
		}
		tmplImg := strings.TrimSpace(resp.TemplateImages[name])
		setter := resp.ImageSetBy[name].Manager
		for _, s := range slots {
			if len(out.Containers) >= mcpRunningCodeMaxEntries {
				out.Omitted++
				continue
			}
			e := s.entry
			if len(slots) > 1 {
				e.Pods = s.pods
				e.Newest = allTimed && newest != "" && ties == 1 && s.newest == newest
			}
			if setter != "" {
				// Attach the template's current field manager only to the slot
				// matching the current template image (and on a mutable-tag
				// rollout where multiple slots share that tag, only the newest
				// cohort), never to an older running cohort.
				switch {
				case tmplImg != "":
					if s.matchesTemplate && (matchedSlots == 1 || e.Newest) {
						e.SetBy = setter
					}
				case len(slots) == 1 || e.Newest:
					e.SetBy = setter
				}
			}
			out.Containers = append(out.Containers, e)
		}
	}
	return out
}

func projectMCPConfigRevision(dep *gitops.Deployment) *mcpConfigRevision {
	if dep == nil {
		return nil
	}
	revision := ""
	for _, src := range dep.Sources {
		if src.Revision == "" {
			continue
		}
		if revision != "" && revision != src.Revision {
			return nil
		}
		revision = src.Revision
	}
	if revision == "" {
		return nil
	}
	return &mcpConfigRevision{Manager: dep.Manager, Revision: compactCommit(revision)}
}

// attachRunningCode adds runningCode (and configRevision when the workload's
// GitOps manager recorded one revision) to get_resource's default answer.
func attachRunningCode(ctx context.Context, cache *k8s.ResourceCache, result map[string]any, kind, group, namespace, name string, uid types.UID) {
	rc, cr := readRunningCode(ctx, cache, kind, group, namespace, name, uid)
	if rc == nil {
		return
	}
	result["runningCode"] = rc
	if cr != nil {
		result["configRevision"] = cr
	}
}

// readRunningCode runs the include=source gates but reads only cached
// registry evidence, so it never contacts a registry. Any refusal or failure
// answers nil for both: they are a convenience, never a reason to fail the
// read that carries them.
func readRunningCode(ctx context.Context, cache *k8s.ResourceCache, kind, group, namespace, name string, uid types.UID) (*mcpRunningCode, *mcpConfigRevision) {
	if _, _, ok := server.WorkloadSourceTarget(kind, group); !ok {
		return nil, nil
	}
	resp, errMsg := readWorkloadSource(ctx, cache, kind, group, namespace, name, uid, true)
	if errMsg != "" || resp == nil {
		return nil, nil
	}
	return projectMCPRunningCode(resp), projectMCPConfigRevision(resp.Deployment)
}
