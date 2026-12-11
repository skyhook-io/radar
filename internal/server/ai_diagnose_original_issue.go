package server

import (
	"net/http"
	"time"

	"github.com/go-chi/chi/v5"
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
	target := issuesapi.Ref{Kind: run.Kind, Group: run.Group, Namespace: run.Namespace, Name: run.Name}
	provider := issues.NewCacheProviderFor(conn)
	if provider == nil {
		s.writeError(w, http.StatusServiceUnavailable, "resource cache not available")
		return
	}
	read, err := s.readResourceIssues(r, provider, resourceIssuesTarget{
		rawKind: target.Kind, group: target.Group, namespace: target.Namespace, name: target.Name,
	}, nil)
	if err != nil {
		s.writeReadFailure(w, read.kind, err, nil)
		return
	}
	var category issuesapi.Category
	if run.IssueSnapshot.Matches(target) {
		category = issuesapi.Category(run.IssueSnapshot.Category)
	}
	response := s.coveredResourceIssues(r, provider, read, category)
	if !k8s.StillBound(r.Context()) || resourceIssuesHandlesChanged(conn, read.subjectCache, read.subjectDynamic) {
		s.writeCollectionFailure(w, read.kind, errReadHandlesChanged)
		return
	}
	result := issuesapi.EvaluateOriginalIssue(run.IssueID, target, run.IssueSnapshot, issuesapi.RecoveryRead{
		Issues: response.Issues, Coverage: response.Coverage, Partial: response.partial(), Evidence: response.Recovery,
	})
	result.CheckedAt = time.Now().UTC()
	s.writeJSON(w, result)
}
