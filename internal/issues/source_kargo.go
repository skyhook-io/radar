package issues

import (
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/skyhook-io/radar/pkg/conditions"
	"github.com/skyhook-io/radar/pkg/gitops"
	"github.com/skyhook-io/radar/pkg/issuesapi"
	"github.com/skyhook-io/radar/pkg/kargo"
)

const (
	ReasonKargoPromotionFailed    = "KargoPromotionFailed"
	ReasonKargoVerificationFailed = "KargoVerificationFailed"
)

const (
	argoProjGroup   = "argoproj.io"
	kindAnalysisRun = "AnalysisRun"
	kindApplication = "Application"
	// factKargoVerification links an AnalysisRun's rows, and its Jobs', to
	// the Kargo verification that ran it.
	factKargoVerification = "kargo_verification"
)

// KargoStageIssues are the current problems a Kargo Stage records: its last
// Promotion Failed or Errored, and the latest verification of the Freight it
// holds Failed or Errored. Both are read from the Stage, which keeps a copy
// of its last Promotion's status, so a Promotion Kargo has already pruned
// still shows. Older failed Promotions are history, and an Aborted one is a
// person's cancellation, so neither is an issue. Both stop Freight from
// moving on through the pipeline, so both are critical.
func KargoStageIssues(gvr schema.GroupVersionResource, u *unstructured.Unstructured) []Issue {
	if !kargo.Is(u, kargo.KindStage) || u.GetDeletionTimestamp() != nil {
		return nil
	}
	stage := kargo.ParseStage(u)
	var out []Issue
	if last := stage.LastPromotion; last != nil && kargo.PromotionFailed(last.Phase) {
		out = append(out, kargoPromotionIssue(gvr, stage, *last))
	}
	if v := stage.FailedVerification(); v != nil {
		out = append(out, kargoVerificationIssue(gvr, u, stage, *v))
	}
	return out
}

func kargoPromotionIssue(gvr schema.GroupVersionResource, stage kargo.Stage, last kargo.PromotionRecord) Issue {
	failure := last.Failure()
	verb := "failed"
	if last.Phase == kargo.PhaseErrored {
		verb = "errored"
	}
	what := "Promotion" + freightPhrase(last.Freight) + " to stage " + stage.Name + " " + verb
	if failure.StepAlias != "" {
		what += " at step " + failure.StepAlias
	}
	msg := reasonFirst(kargo.Cause(failure.Message), what)
	if strings.TrimSpace(failure.Message) == "" {
		msg += " Kargo recorded no reason."
	}
	// The Stage doesn't record when the Promotion was created.
	promotions := gvr
	promotions.Resource = "promotions"
	issue := newConditionIssue(promotions, kargo.KindPromotion, stage.Namespace, last.Name, SeverityCritical, ReasonKargoPromotionFailed,
		msg, last.FinishedAt, !last.FinishedAt.IsZero(), ReasonKargoPromotionFailed, time.Time{})
	issue.RequiredReads = kargoEvidence(gvr, stage.Namespace)
	// Its Stage's related Issues and a kind=Stage list find it through here.
	issue.AffectedRefs = []Ref{{Group: kargo.Group, Kind: kargo.KindStage, Namespace: stage.Namespace, Name: stage.Name}}
	return issue
}

// reasonFirst leads with the error, because a list row cuts the end off and
// already names the object, then says what it happened to.
func reasonFirst(reason, what string) string {
	reason = strings.TrimRight(strings.TrimSpace(reason), ".")
	if reason == "" {
		return what + "."
	}
	return reason + ". " + what + "."
}

func kargoVerificationIssue(gvr schema.GroupVersionResource, u *unstructured.Unstructured, stage kargo.Stage, v kargo.Verification) Issue {
	outcome := " failed"
	if v.Phase == "Error" {
		outcome = " couldn't run"
	}
	msg := reasonFirst(v.Message, "Verification"+freightsPhrase(stage.Current)+" in stage "+stage.Name+outcome)
	if v.AnalysisRun != nil {
		msg += " AnalysisRun " + v.AnalysisRun.Name + " has the details."
	}
	at, known := v.FinishTime, !v.FinishTime.IsZero()
	if !known {
		at, known = v.StartTime, !v.StartTime.IsZero()
	}
	issue := newConditionIssue(gvr, kargo.KindStage, stage.Namespace, stage.Name, SeverityCritical, ReasonKargoVerificationFailed,
		msg, at, known, ReasonKargoVerificationFailed, u.GetCreationTimestamp().Time)
	issue.RequiredReads = kargoEvidence(gvr, stage.Namespace)
	// The AnalysisRun's related Issues find the verification through here,
	// and its rows and its Job's are linked back to the Stage.
	if run := v.AnalysisRun; run != nil && run.Name != "" {
		namespace := run.Namespace
		if namespace == "" {
			namespace = stage.Namespace
		}
		issue.AffectedRefs = []Ref{{Group: argoProjGroup, Kind: kindAnalysisRun, Namespace: namespace, Name: run.Name}}
	}
	return issue
}

// kargoEvidence is the read a finding about a namespaced Kargo object rests
// on: listing that kind (Stages for both Kargo findings). Exact, so a caller
// who sees the namespace but may not list the kind doesn't get the failure
// messages and versions its status records.
func kargoEvidence(gvr schema.GroupVersionResource, namespace string) []EvidenceRead {
	return []EvidenceRead{{Group: kargo.Group, Resource: gvr.Resource, Namespace: namespace, Verb: "list", Exact: true}}
}

func freightPhrase(f *kargo.FreightRef) string {
	if f == nil {
		return ""
	}
	return freightsPhrase([]kargo.FreightRef{*f})
}

func freightsPhrase(freight []kargo.FreightRef) string {
	var labels []string
	for _, f := range freight {
		labels = append(labels, f.Labels()...)
	}
	if len(labels) == 0 {
		return ""
	}
	return " of " + strings.Join(labels, ", ")
}

// kargoGenericConditionTypes narrows the generic condition walk for a Kargo
// Stage. Kargo copies the last Promotion's or verification's outcome onto
// Ready; KargoStageIssues already reports the failures, and an Aborted one
// is a cancellation, so that Ready is left out. Healthy and any other Ready
// reason are still read.
func kargoGenericConditionTypes(u *unstructured.Unstructured, condTypes []string) []string {
	ready, ok := conditions.Find(u, "Ready")
	if !ok || ready.Status != "False" {
		return condTypes
	}
	switch ready.Reason {
	case "LastPromotionFailed", "LastPromotionErrored", "LastPromotionAborted",
		"VerificationFailed", "VerificationError", "VerificationAborted":
		out := make([]string, 0, len(condTypes))
		for _, t := range condTypes {
			if t != "Ready" {
				out = append(out, t)
			}
		}
		return out
	}
	return condTypes
}

// kargoStagesDeployingTo are the Stages outside namespaces whose Argo CD
// Applications deploy into one of them, so a view of an app namespace shows
// the Kargo findings about what is deployed there. Each Stage is returned
// once, with the namespace of the Application that puts it there. The
// findings keep the Stage's own namespace and evidence read, so a caller who
// can't list Stages there still doesn't get them. Stages and
// Applications that couldn't be read are reported through gap, so a missing row
// isn't read as no issue.
func kargoStagesDeployingTo(p Provider, stageGVR schema.GroupVersionResource, namespaces []string, gap func(issuesapi.UncheckedKind, issuesapi.UncheckedReason)) []kargoStageVia {
	stageKind := issuesapi.UncheckedKind{Group: kargo.Group, Kind: kargo.KindStage}
	appKind := issuesapi.UncheckedKind{Group: argoProjGroup, Kind: kindApplication}
	stages, err := p.ListDynamicAllNamespacesReadOnly(stageGVR)
	if err != nil {
		gap(stageKind, issuesapi.UncheckedReasonReadFailed)
		return nil
	}
	syncs, _ := p.(dynamicReadinessProvider)
	if syncs != nil {
		if reason := syncs.dynamicSyncGap(stageGVR, nil); reason != "" {
			gap(stageKind, reason)
		}
	}
	appGVR, ok := argoCDApplicationGVR(p)
	if !ok {
		if slices.ContainsFunc(stages, func(u *unstructured.Unstructured) bool {
			apps, _ := kargo.ArgoCDApps(u)
			return kargo.Is(u, kargo.KindStage) && len(apps) > 0
		}) {
			gap(appKind, issuesapi.UncheckedReasonReadFailed)
		}
		return nil
	}
	appsByNamespace := map[string]map[string]string{}
	destination := func(app kargo.ObjectRef) string {
		apps, read := appsByNamespace[app.Namespace]
		if !read {
			apps = map[string]string{}
			items, err := p.ListDynamicReadOnly(appGVR, app.Namespace)
			if err != nil {
				gap(appKind, issuesapi.UncheckedReasonReadFailed)
			} else {
				if syncs != nil {
					if reason := syncs.dynamicSyncGap(appGVR, []string{app.Namespace}); reason != "" {
						gap(appKind, reason)
					}
				}
				for _, item := range items {
					if !gitops.IsInClusterDestination(item) {
						continue
					}
					ns, _, _ := unstructured.NestedString(item.Object, "spec", "destination", "namespace")
					apps[item.GetName()] = ns
				}
			}
			appsByNamespace[app.Namespace] = apps
		}
		return apps[app.Name]
	}
	var out []kargoStageVia
	for _, u := range stages {
		if !kargo.Is(u, kargo.KindStage) || slices.Contains(namespaces, u.GetNamespace()) {
			continue
		}
		apps, _ := kargo.ArgoCDApps(u)
		if i := slices.IndexFunc(apps, func(app kargo.ObjectRef) bool {
			ns := destination(app)
			return ns != "" && slices.Contains(namespaces, ns)
		}); i >= 0 {
			out = append(out, kargoStageVia{stage: u, appNamespace: apps[i].Namespace})
		}
	}
	return out
}

// kargoStageVia is a Stage shown under a namespace one of its Argo CD
// Applications deploys to, and the namespace that Application is in.
type kargoStageVia struct {
	stage        *unstructured.Unstructured
	appNamespace string
}

// issues are the Stage's findings, each also resting on the caller's read of
// the Application: where it deploys is that Application's fact, not the Stage's.
func (v kargoStageVia) issues(stageGVR schema.GroupVersionResource) []Issue {
	found := KargoStageIssues(stageGVR, v.stage)
	for i := range found {
		found[i].RequiredReads = append(found[i].RequiredReads, EvidenceRead{Group: argoProjGroup, Resource: "applications", Namespace: v.appNamespace, Verb: "list", Exact: true})
	}
	return found
}

func argoCDApplicationGVR(p Provider) (schema.GroupVersionResource, bool) {
	for _, gvr := range p.WatchedDynamic() {
		if gvr.Group == argoProjGroup && p.KindForGVR(gvr) == kindApplication {
			return gvr, true
		}
	}
	return schema.GroupVersionResource{}, false
}

// jobControllerProvider resolves a Job's controller, which a Job's own issue
// row doesn't carry.
type jobControllerProvider interface {
	JobController(namespace, name string) (Ref, bool)
}

// addKargoVerificationEdges points the rows of the AnalysisRun a failed Kargo
// verification ran (the run itself, the Pods it rolls up, and its Jobs) at
// the verification, so each says which Stage's check it is.
func addKargoVerificationEdges(verification Issue, edges *[]incidentEdge, p Provider, flat []Issue, groupedByID map[string]Issue) {
	if verification.Group != kargo.Group || verification.Reason != ReasonKargoVerificationFailed {
		return
	}
	jobs, _ := p.(jobControllerProvider)
	for _, run := range verification.AffectedRefs {
		if run.Group != argoProjGroup || run.Kind != kindAnalysisRun {
			continue
		}
		_, _, _, ids := collectRelated(groupedByID, func(yield func(Ref, Issue)) {
			for _, f := range flat {
				own := Ref{Group: f.Group, Kind: f.Kind, Namespace: f.Namespace, Name: f.Name}
				switch {
				case own == run, f.Owner == run:
				case jobs != nil && f.Group == "batch" && f.Kind == "Job":
					if owner, ok := jobs.JobController(f.Namespace, f.Name); !ok || owner != run {
						continue
					}
				default:
					continue
				}
				yield(own, f)
			}
		})
		recordIncidentEdges(edges, verification, factKargoVerification, issuesapi.ConfidenceHigh, ids)
	}
}
