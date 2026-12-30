package server

import (
	"context"
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/skyhook-io/radar/internal/ai"
	"github.com/skyhook-io/radar/internal/issues"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

func (s *Server) diagnoseIssueSnapshot(r *http.Request, target issuesapi.Ref, issueID string) *issuesapi.IssueSnapshot {
	if issueID == "" {
		return nil
	}
	conn := k8s.BoundOrCurrent(r.Context())
	provider := issues.NewCacheProviderFor(conn)
	if provider == nil {
		return nil
	}
	read, err := s.readResourceIssues(r, provider, resourceIssuesTarget{
		rawKind: target.Kind, group: target.Group, namespace: target.Namespace, name: target.Name,
	}, nil)
	if err != nil || resourceIssuesHandlesChanged(conn, read.subjectCache, read.subjectDynamic) {
		return nil
	}
	for _, issue := range read.related {
		if issue.ID == issueID && issuesapi.IssueMatchesRef(issue, target) {
			snapshot := issuesapi.SnapshotIssue(issue, time.Now())
			return &snapshot
		}
	}
	return nil
}

func (s *Server) handleDiagnoseOriginalIssue(w http.ResponseWriter, r *http.Request) {
	runs, ok := s.aiReady(w)
	if !ok {
		return
	}
	run := runs.Get(chi.URLParam(r, "id"))
	if run == nil || run.IssueID == "" {
		s.writeError(w, http.StatusNotFound, "no issue is linked to this investigation")
		return
	}
	conn := k8s.BoundOrCurrent(r.Context())
	if run.Context != conn.ContextName() {
		s.writeError(w, http.StatusConflict, "this investigation belongs to a different Kubernetes context")
		return
	}
	provider := issues.NewCacheProviderFor(conn)
	if provider == nil {
		s.writeError(w, http.StatusServiceUnavailable, "resource cache not available")
		return
	}
	result, kind, err := s.readDiagnoseOriginalIssue(r, run, provider)
	if err != nil {
		s.writeReadFailure(w, kind, err, nil)
		return
	}
	s.writeJSON(w, result)
}

// The local engine is disabled under proxy/OIDC auth. Use the same
// connection admission and coverage checks as the investigation drawer.
func (s *Server) recheckDiagnoseIssue(ctx context.Context, run *ai.Run, connectionID string) issuesapi.OriginalIssueObservation {
	unknown := issuesapi.OriginalIssueObservation{Status: "unknown"}
	admission, err := k8s.CaptureServingConnection()
	if err != nil || connectionID == "" || admission.ID() != connectionID || admission.Connection().ContextName() != run.Context {
		return unknown
	}
	provider := issues.NewCacheProviderFor(admission.Connection())
	if provider == nil {
		return unknown
	}
	r, err := http.NewRequestWithContext(admission.Bind(ctx), http.MethodGet, "/api/diagnose/runs/"+run.ID+"/original-issue", nil)
	if err != nil {
		return unknown
	}
	result, _, err := s.readDiagnoseOriginalIssue(r, run, provider)
	if err != nil || ctx.Err() != nil {
		return unknown
	}
	return result
}

func (s *Server) readDiagnoseOriginalIssue(r *http.Request, run *ai.Run, provider *issues.CacheProvider) (issuesapi.OriginalIssueObservation, string, error) {
	conn := k8s.BoundOrCurrent(r.Context())
	target := issuesapi.Ref{Kind: run.Kind, Group: run.Group, Namespace: run.Namespace, Name: run.Name}
	read, err := s.readResourceIssues(r, provider, resourceIssuesTarget{
		rawKind: target.Kind, group: target.Group, namespace: target.Namespace, name: target.Name,
	}, nil)
	if err != nil {
		return issuesapi.OriginalIssueObservation{}, read.kind, err
	}
	var category issuesapi.Category
	if run.IssueSnapshot.Matches(target) {
		category = issuesapi.Category(run.IssueSnapshot.Category)
	}
	response := s.coveredResourceIssues(r, provider, read, category)
	if !k8s.StillBound(r.Context()) || resourceIssuesHandlesChanged(conn, read.subjectCache, read.subjectDynamic) {
		return issuesapi.OriginalIssueObservation{}, read.kind, errReadHandlesChanged
	}
	result := issuesapi.EvaluateOriginalIssue(run.IssueID, target, run.IssueSnapshot, issuesapi.RecoveryRead{
		Issues: response.Issues, Coverage: response.Coverage, Partial: response.partial(), Evidence: response.Recovery,
	})
	result.CheckedAt = time.Now().UTC()
	return result, read.kind, nil
}
