// Package scaleverify checks the evidence for a healthy assessment after a scale.
// Each caller authenticates its own tool results and binds citations before assessment.
package scaleverify

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/prometheus/prometheus/model/labels"
	"github.com/prometheus/prometheus/promql/parser"
	aicontext "github.com/skyhook-io/radar/pkg/ai/context"
	"github.com/skyhook-io/radar/pkg/investigation"
	"github.com/skyhook-io/radar/pkg/resourceid"
)

// Check belongs to one verification turn. The target and count come
// from the executed action. Only the latest bound observations can support it.
type Check struct {
	Group, Kind, Namespace, Name, UID string
	Replicas                          int32
	Since                             time.Time

	readRef, waitRef               string
	readGeneration, waitGeneration int64
	counts                         string
	symptoms                       map[string]bool
}

// Instruction is appended to the ordinary read-only verification prompt.
func (v *Check) Instruction() string {
	if v.UID == "" {
		return "\nThe scale target could not be identified reliably. Report inconclusive."
	}
	return fmt.Sprintf("\nThe scale requested %d replicas. Call wait_for with condition=rollout, name=%q, namespace=%q, kind=%q, group=%q, uid=%q and timeout_seconds=45. "+
		"If still waiting, retry once within the turn budget. Then read the same target with get_resource(include=identity). Cite both results in the verdict. "+
		"A healthy assessment also requires a separate current citation (role=symptom) that addresses the original problem. "+
		"Use named workload logs without grep after %s, a complete unfiltered issues list for its namespace or a Prometheus query with numeric samples and exact namespace and workload (or lowercase kind) label matchers on each selector. "+
		"Use a current query without end, offset or @. The last evaluation must follow the scale. A rate window may include earlier traffic. "+
		"An empty metric result is not zero. If evidence is missing, report inconclusive.",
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
		Name, Kind, Namespace, UID, Group, Condition, Query, End, Include string
		Filter, Severity, View, Blocker, After, Grep                      string
		Previous                                                          bool
	}
	if json.Unmarshal([]byte(arguments), &args) != nil {
		return
	}
	if builtin, ok := resourceid.BuiltinForName(args.Kind); ok {
		args.Kind = builtin.Kind
	}
	sameKind := strings.EqualFold(args.Kind, v.Kind) || strings.EqualFold(args.Kind, v.Kind+"s")
	named := args.Namespace == v.Namespace && args.Name == v.Name && (args.Group == "" || args.Group == v.Group) && sameKind
	switch tool {
	case "get_resource":
		if !named {
			return
		}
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
	case "wait_for":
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
	case "get_workload_logs", "issues", "query_prometheus":
		if !usable || v.Since.IsZero() {
			return
		}
		switch tool {
		case "query_prometheus":
			if args.End != "" || !v.currentQuery(args.Query) || !v.hasMetricSamples(result) {
				return
			}
		case "issues":
			// An empty list is useful only when it covers the whole namespace.
			var list struct {
				Issues    []json.RawMessage
				Total     *int
				Matched   *int              `json:"total_matched"`
				Errors    int               `json:"filter_errors"`
				Unchecked []json.RawMessage `json:"unchecked_sources"`
			}
			if args.Namespace != v.Namespace || args.Filter != "" || args.Kind != "" || args.Severity != "" ||
				args.View != "" || args.Blocker != "" || args.After != "" ||
				json.Unmarshal([]byte(result), &list) != nil || list.Issues == nil || list.Total == nil || list.Matched == nil ||
				*list.Total != len(list.Issues) || *list.Matched != len(list.Issues) || list.Errors != 0 || len(list.Unchecked) != 0 {
				return
			}
		default:
			var bundle struct {
				Logs []struct {
					Logs  aicontext.FilteredLogs
					Error string
				}
			}
			if args.Namespace != v.Namespace || args.Name != v.Name || args.Previous || args.Grep != "" ||
				json.Unmarshal([]byte(result), &bundle) != nil || len(bundle.Logs) == 0 {
				return
			}
			seen := false
			for _, stream := range bundle.Logs {
				if stream.Error != "" {
					return
				}
				// Radar requests kubelet timestamps. A tail of a surviving
				// pod can contain only lines written before the scale.
				for _, line := range stream.Logs.Lines {
					stamp, message, _ := strings.Cut(line, " ")
					if at, err := time.Parse(time.RFC3339Nano, stamp); err == nil && at.After(v.Since) && strings.TrimSpace(message) != "" {
						seen = true
						break
					}
				}
			}
			if !seen {
				return
			}
		}
		if args.Kind != "" && !sameKind {
			return
		}
		if tool == "get_workload_logs" && args.Kind == "" && v.Kind != "Deployment" {
			return
		}
		if v.symptoms == nil {
			v.symptoms = make(map[string]bool)
		}
		v.symptoms[ref] = true
	}
}

// The agent can revisit the incident window in the same turn. A shifted
// expression can return today's timestamp for yesterday's value. Check every
// selector and enclosing subquery, including inside aggregations.
func (v *Check) currentQuery(query string) bool {
	expr, err := parser.NewParser(parser.Options{}).ParseExpr(query)
	if err != nil {
		return false
	}
	found, valid := false, true
	parser.Inspect(expr, func(node parser.Node, _ []parser.Node) error {
		switch n := node.(type) {
		case *parser.SubqueryExpr:
			valid = valid && n.Timestamp == nil && n.StartOrEnd == 0 && n.OriginalOffset == 0 && n.OriginalOffsetExpr == nil
		case *parser.VectorSelector:
			found = true
			var namespace, workload bool
			for _, m := range n.LabelMatchers {
				if m.Type != labels.MatchEqual {
					continue
				}
				namespace = namespace || (m.Name == "namespace" && m.Value == v.Namespace)
				workload = workload || ((m.Name == "workload" || m.Name == strings.ToLower(v.Kind)) && m.Value == v.Name)
			}
			valid = valid && namespace && workload && n.Timestamp == nil && n.StartOrEnd == 0 && n.OriginalOffset == 0 && n.OriginalOffsetExpr == nil
		}
		return nil
	})
	return found && valid
}

// Radar encodes non-finite samples as null. A numeric zero is evidence,
// while missing series, partial responses and a gap at the end are not.
func (v *Check) hasMetricSamples(result string) bool {
	var response struct {
		Partial, Truncated bool
		SeriesCount        int
		Series             []struct {
			DataPoints []struct {
				Timestamp int64
				Value     *float64
			}
		}
	}
	if json.Unmarshal([]byte(result), &response) != nil || response.Partial || response.Truncated ||
		len(response.Series) == 0 || response.SeriesCount != len(response.Series) {
		return false
	}
	for _, series := range response.Series {
		points := series.DataPoints
		if len(points) == 0 || points[len(points)-1].Value == nil || points[len(points)-1].Timestamp <= v.Since.Unix() {
			return false
		}
	}
	return true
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

// Assess considers only linked citations, never the agent's prose.
func (v *Check) Assess(evidence []investigation.EvidenceItem) Assessment {
	var read, wait, symptom bool
	for _, e := range evidence {
		if e.Status != investigation.Linked || e.Ref == "" {
			continue
		}
		read = read || e.Ref == v.readRef
		wait = wait || e.Ref == v.waitRef
		symptom = symptom || (e.Role == investigation.RoleSymptom && v.symptoms[e.Ref])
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
		report = "Check the original alert, workload logs or request metrics for the symptom."
	}
	a := Assessment{Supported: confirmed && symptom, Inconclusive: investigation.Verdict{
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
