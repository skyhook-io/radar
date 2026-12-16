package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"k8s.io/client-go/kubernetes/fake"

	"github.com/skyhook-io/radar/internal/auth"
	"github.com/skyhook-io/radar/internal/k8s"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

// A caller who can't list Nodes gets neither node fault Issues nor their
// reviewed action pointers; one who can gets both.
func TestNodeFaultReviewedActionsFollowTheIssueGate(t *testing.T) {
	useTestResourceCache(t, fake.NewClientset(k8s.NodeFaultTestObjects()...))
	s := newAuthServer(auth.Config{Mode: "proxy"})
	user := &auth.User{Username: "reader"}
	perms := &auth.UserPermissions{}
	s.seedUserPerms(user.Username, nil, perms)
	for _, granted := range []bool{false, true} {
		perms.SetCanI("list", "", "nodes", "", granted)
		w := httptest.NewRecorder()
		s.handleIssues(w, requestWithUser(http.MethodGet, "/api/issues?kind=Node", user))
		if w.Code != http.StatusOK {
			t.Fatalf("status %d: %s", w.Code, w.Body.String())
		}
		var resp issuesapi.Response
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatal(err)
		}
		pointers := 0
		for _, i := range resp.Issues {
			if i.Kind == "Node" {
				pointers += len(i.ReviewedActions)
			}
		}
		if granted && pointers != 4 {
			t.Errorf("with list nodes: %d pointers in %+v, want 4", pointers, resp.Issues)
		}
		if !granted && (len(resp.Issues) != 0 || pointers != 0) {
			t.Errorf("without list nodes: %+v", resp.Issues)
		}
	}
}
