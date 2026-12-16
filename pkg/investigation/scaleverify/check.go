// Package scaleverify checks the evidence for a healthy assessment after a scale.
// Each caller authenticates its own tool results and binds citations before assessment.
package scaleverify

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/skyhook-io/radar/pkg/investigation"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// Check belongs to one verification turn. The target and count come
// from the executed action. Only the latest bound observations can support it.
type Check struct {
	Group, Kind, Namespace, Name, UID string
	Replicas                          int32
	Since                             time.Time

	// Non-nil for a linked issue, including an unavailable observation. The
	// host supplies the result of its own authorized recheck, never model text.
	OriginalIssue *issuesapi.OriginalIssueObservation

	readRef, waitRef               string
	readGeneration, waitGeneration int64
	counts                         string
	otherReads                     map[string]bool
}

// Instruction is appended to the ordinary read-only verification prompt.
func (v *Check) Instruction() string {
	if v.UID == "" {
		return "\nThe scale target could not be identified reliably. Report inconclusive."
	}
	return fmt.Sprintf("\nThe scale requested %d replicas. Call wait_for with condition=rollout, name=%q, namespace=%q, kind=%q, group=%q, uid=%q and timeout_seconds=45. "+
		"If still waiting, retry once within the turn budget. Then read the same target with get_resource(include=identity). Cite both results in the verdict. "+
		"Choose a separate read that tests the original symptom after %s. Cite it in evidence with role=symptom and a claim explaining what you checked, what you observed and how it compares to the original problem. "+
		"A fresh call can return historical data. Check the time window and scope. Missing samples, a quiet workload or partial coverage cannot establish recovery. Report inconclusive if unsure.",
		v.Replicas, v.Name, v.Namespace, v.Kind, v.Group, v.UID, v.Since.UTC().Format(time.RFC3339Nano))
}

// Observe takes a completed tool call from this verification turn. A failed
// or truncated repeat invalidates the preceding observation of that target.
func (v *Check) Observe(tool, arguments, result, ref string, usable bool) {
	if v.UID == "" {
		return
	}
	// A transport failure can lack a reference. It may withdraw earlier
	// evidence for the same target but can never establish a fresh observation.
	usable = usable && ref != ""
	var args struct {
		Name, Kind, Namespace, UID, Group, Condition, Include string
	}
	if (tool == "get_resource" || tool == "wait_for") && json.Unmarshal([]byte(arguments), &args) != nil {
		return
	}
	if builtin, ok := resourceid.BuiltinForName(args.Kind); ok {
		args.Kind = builtin.Kind
	}
	sameKind := strings.EqualFold(args.Kind, v.Kind) || strings.EqualFold(args.Kind, v.Kind+"s")
	named := args.Namespace == v.Namespace && args.Name == v.Name && (args.Group == "" || args.Group == v.Group) && sameKind
	switch {
	case tool == "get_resource" && named:
		type workload struct {
			Kind, APIVersion string
			Metadata         struct {
				Name, Namespace string
				Generation      int64
			}
			Spec   struct{ Replicas *int32 }
			Status struct{ ReadyReplicas, Replicas int32 }
		}
		// context=none without includes returns a bare resource. Other reads
		// wrap it in resource and may supply a separate identity.
		var read struct {
			workload
			Resource *workload
			Identity struct {
				Generation int64
				UID        string
			}
		}
		previousGeneration, previousRef, previousCounts := v.readGeneration, v.readRef, v.counts
		v.readGeneration, v.readRef, v.counts = 0, "", ""
		if !usable || json.Unmarshal([]byte(result), &read) != nil {
			return
		}
		obj := read.Resource
		if obj == nil {
			obj = &read.workload
		}
		if obj.Spec.Replicas == nil || obj.Kind != v.Kind || resourceid.GroupFromAPIVersion(obj.APIVersion) != v.Group ||
			obj.Metadata.Name != v.Name || obj.Metadata.Namespace != v.Namespace {
			return
		}
		want, status := *obj.Spec.Replicas, obj.Status
		ready := want == v.Replicas && status.Replicas == want && status.ReadyReplicas == want
		if !slices.ContainsFunc(strings.Split(args.Include, ","), func(token string) bool { return strings.TrimSpace(token) == "identity" }) {
			// A follow-up read for context cannot establish identity. Keep an
			// existing receipt only if this observation still agrees with it.
			if ready && obj.Metadata.Generation == previousGeneration && (read.Identity.UID == "" || read.Identity.UID == v.UID) {
				v.readGeneration, v.readRef, v.counts = previousGeneration, previousRef, previousCounts
			}
			return
		}
		if read.Identity.UID != v.UID {
			return
		}
		v.readRef = ref
		v.counts = fmt.Sprintf("The workload requests %d replicas. %d of %d current replicas are ready.", want, status.ReadyReplicas, status.Replicas)
		if ready {
			v.readGeneration = read.Identity.Generation
		}
	case tool == "wait_for":
		if !named || (args.Condition != "" && args.Condition != "rollout") {
			return
		}
		v.waitRef, v.waitGeneration = "", 0
		if !usable || args.UID != v.UID {
			return
		}
		var wait struct {
			State, Condition, Kind, APIVersion, Namespace, Name string
			Objects                                             []struct {
				UID, Name          string
				Met                bool
				Generation         int64
				ObservedGeneration json.Number
				Replicas           *struct{ Desired, Ready *int32 }
			}
		}
		if json.Unmarshal([]byte(result), &wait) != nil || wait.State != "met" || wait.Condition != "rollout" ||
			wait.Namespace != v.Namespace || wait.Name != v.Name || wait.Kind != v.Kind || resourceid.GroupFromAPIVersion(wait.APIVersion) != v.Group || len(wait.Objects) != 1 {
			return
		}
		obj := wait.Objects[0]
		observed, err := obj.ObservedGeneration.Int64()
		if err != nil || !obj.Met || obj.UID != v.UID || obj.Name != v.Name || observed != obj.Generation {
			return
		}
		// Argo's rollout result reports phase and generation. Its counts
		// come from the named read of the same object and generation.
		if r := obj.Replicas; r != nil {
			if r.Desired == nil || r.Ready == nil || *r.Desired != v.Replicas || *r.Ready != v.Replicas {
				return
			}
		} else if v.Kind != "Rollout" {
			return
		}
		v.waitRef, v.waitGeneration = ref, obj.Generation
	case usable && investigation.IsReadOnlyTool(tool) && strings.TrimSpace(result) != "":
		// The host authenticates the turn and the response. The agent judges
		// which signal addresses the symptom. Repeated controller reads above
		// cannot double as independent evidence.
		if v.otherReads == nil {
			v.otherReads = make(map[string]bool)
		}
		v.otherReads[ref] = true
	}
}

// Assessment records which cited evidence supported the scale. Relevance of
// the symptom to the incident remains a judgment for the investigating agent.
type Assessment struct {
	ReadRef   string
	Supported bool
	// Inconclusive replaces an unsupported all-clear, including one that
	// contradicts the caller's separate record of the execution outcome.
	Inconclusive investigation.Verdict
}

// Assess separates controller state, detector clearance and the agent’s cited observations.
func (v *Check) Assess(evidence []investigation.EvidenceItem) Assessment {
	var read, wait, symptom bool
	for _, e := range evidence {
		if e.Status != investigation.Linked || e.Ref == "" {
			continue
		}
		read = read || e.Ref == v.readRef
		wait = wait || e.Ref == v.waitRef
		symptom = symptom || (e.Role == investigation.RoleSymptom && v.otherReads[e.Ref] && strings.TrimSpace(e.Claim) != "")
	}
	confirmed := read && wait && v.readGeneration > 0 && v.readGeneration == v.waitGeneration
	summary := fmt.Sprintf("Radar could not confirm the requested scale to %d replicas.", v.Replicas)
	if v.UID == "" {
		summary = "Radar could not confirm which workload was scaled."
	}
	report := "Check the workload rollout and Pod events to see whether the controller applied the requested scale."
	if read {
		report = v.counts + " " + report
	}
	if confirmed {
		summary = fmt.Sprintf("The controller reached %d replicas. Recovery of the original symptom is unconfirmed.", v.Replicas)
		report = "Check the original symptom again and cite what the fresh observation shows."
		if v.OriginalIssue != nil {
			switch v.OriginalIssue.Status {
			case "cleared":
				summary = fmt.Sprintf("The controller reached %d replicas and the original issue cleared.", v.Replicas)
				report = "Radar could not confirm broader recovery. Check the affected service directly."
			case "active":
				summary = fmt.Sprintf("The controller reached %d replicas, but Radar still detects the original issue.", v.Replicas)
				report = "Review the current issue evidence before taking further action."
			default:
				report = "Radar could not confirm the original issue cleared. Review the latest issue status in Findings."
			}
		}
	}
	cleared := v.OriginalIssue == nil || v.OriginalIssue.Status == "cleared"
	a := Assessment{Supported: confirmed && cleared && symptom, Inconclusive: investigation.Verdict{
		Inconclusive: true, Summary: summary, Report: report,
	}}
	if read {
		a.ReadRef = v.readRef
		a.Inconclusive.Evidence = append(a.Inconclusive.Evidence, investigation.EvidenceItem{Ref: v.readRef, Status: investigation.Linked, Role: investigation.RoleContext, Claim: v.counts})
	}
	if wait {
		a.Inconclusive.Evidence = append(a.Inconclusive.Evidence, investigation.EvidenceItem{Ref: v.waitRef, Status: investigation.Linked, Role: investigation.RoleContext, Claim: "Controller rollout observation."})
	}
	return a
}
