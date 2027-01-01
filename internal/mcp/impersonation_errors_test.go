package mcp

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/skyhook-io/radar/internal/helm"
	"github.com/skyhook-io/radar/internal/k8s"
	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/readreason"
)

func TestImpersonationErrorCodesNameOnlyRadarsRefusals(t *testing.T) {
	echo := `Deployment.apps "web" is invalid: metadata.labels: Invalid value: "` + k8s.RadarCeilingMessage + `": a valid label must be 63 characters or less`
	// call runs a tool that makes one Kubernetes call as user (none when nil)
	// and fails with text built from its error.
	call := func(user *pkgauth.User, text func(error) string, isError bool) string {
		t.Helper()
		handler := impersonationErrorCodes(func(ctx context.Context, _ string, _ mcpsdk.Request) (mcpsdk.Result, error) {
			var err error
			if user != nil {
				client, cerr := kubernetes.NewForConfig(k8s.UserRESTConfig(&rest.Config{Host: "http://127.0.0.1:1"}, user))
				if cerr != nil {
					t.Fatal(cerr)
				}
				_, err = client.AppsV1().Deployments("shop").Get(ctx, "web", metav1.GetOptions{})
			}
			return &mcpsdk.CallToolResult{IsError: isError, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: text(err)}}}, nil
		})
		result, err := handler(context.Background(), "tools/call", nil)
		if err != nil {
			t.Fatal(err)
		}
		return result.(*mcpsdk.CallToolResult).Content[0].(*mcpsdk.TextContent).Text
	}
	fixed := func(s string) func(error) string { return func(error) string { return s } }
	failed := func(err error) string { return "failed to get deployment: " + err.Error() }

	if got := call(nil, fixed(echo), true); got != echo {
		t.Fatalf("legacy echo changed: %q", got)
	}

	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })

	if got := call(nil, fixed(echo), true); got != echo {
		t.Fatalf("constrained echo named: %q", got)
	}
	masters := &pkgauth.User{Username: "root", Groups: []string{"system:masters"}}
	if got := call(masters, failed, true); got != "failed to get deployment: "+k8s.MastersRefusalMessage+" (error_code: impersonation_identity_unsupported)" {
		t.Fatalf("masters = %q", got)
	}
	// Radar's refusal of one resource doesn't speak for the whole uninstall.
	incomplete := func(err error) string {
		e := &helm.UninstallIncompleteError{Requested: 2, Failures: []error{err, errors.New("storage unavailable")}}
		return uninstallIncompleteForAgent(e, e).Error()
	}
	if got := call(masters, incomplete, true); strings.Count(got, "error_code: ") != 1 || !strings.HasSuffix(got, "(error_code: uninstall_incomplete)") || !strings.Contains(got, k8s.MastersRefusalMessage) {
		t.Fatalf("incomplete uninstall = %q", got)
	}
	if got := call(masters, failed, false); got != "failed to get deployment: "+k8s.MastersRefusalMessage {
		t.Fatalf("a successful result changed: %q", got)
	}
}

func TestImpersonationErrorCodesLeaveJSONErrorsParseable(t *testing.T) {
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })
	masters := &pkgauth.User{Username: "root", Groups: []string{"system:masters"}}
	handler := impersonationErrorCodes(func(ctx context.Context, _ string, _ mcpsdk.Request) (mcpsdk.Result, error) {
		client, err := kubernetes.NewForConfig(k8s.UserRESTConfig(&rest.Config{Host: "http://127.0.0.1:1"}, masters))
		if err != nil {
			t.Fatal(err)
		}
		_, err = client.CoreV1().Secrets("shop").Get(ctx, "db", metav1.GetOptions{})
		result, ok := readErrorResult(readErrorf(readreason.ReadError, "Radar couldn't read Secret %q (%w).", "db", err))
		if !ok {
			t.Fatal("not a read error")
		}
		return result, nil
	})
	result, err := handler(context.Background(), "tools/call", nil)
	if err != nil {
		t.Fatal(err)
	}
	text := result.(*mcpsdk.CallToolResult).Content[0].(*mcpsdk.TextContent).Text
	if !json.Valid([]byte(text)) {
		t.Fatalf("text is no longer JSON: %s", text)
	}
}

// A call the ceiling and the user's own permissions both refuse keeps the
// user's denial as it is, with no Radar code.
func TestImpersonationErrorCodesLeaveTheUsersOwnDenial(t *testing.T) {
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "subjectaccessreviews") {
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{"apiVersion":"authorization.k8s.io/v1","status":{"allowed":false}}`))
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Code: http.StatusForbidden, Reason: metav1.StatusReasonForbidden, Message: "forbidden"})
	}))
	t.Cleanup(srv.Close)
	handler := impersonationErrorCodes(func(ctx context.Context, _ string, _ mcpsdk.Request) (mcpsdk.Result, error) {
		client, err := kubernetes.NewForConfig(k8s.UserRESTConfig(&rest.Config{Host: srv.URL}, &pkgauth.User{Username: "alice"}))
		if err != nil {
			t.Fatal(err)
		}
		err = client.AppsV1().Deployments("shop").Delete(ctx, "web", metav1.DeleteOptions{})
		// Radar recorded the denial as the user's own: a 403 with no code.
		if refusal, found := k8s.ImpersonationRefusalInContext(ctx, err.Error()); !found || refusal.Code != "" || refusal.Status != http.StatusForbidden {
			t.Errorf("recorded refusal = %+v (found %v), want the user's own 403", refusal, found)
		}
		return &mcpsdk.CallToolResult{IsError: true, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: "failed to delete deployment: " + err.Error()}}}, nil
	})
	result, err := handler(context.Background(), "tools/call", nil)
	if err != nil {
		t.Fatal(err)
	}
	want := `failed to delete deployment: deployments.apps "web" is forbidden: User "alice" cannot delete resource "deployments" in API group "apps" in the namespace "shop"`
	if got := result.(*mcpsdk.CallToolResult).Content[0].(*mcpsdk.TextContent).Text; got != want {
		t.Fatalf("both refuse = %q, want %q", got, want)
	}
}

func TestSecretWriteImpersonationErrorCodes(t *testing.T) {
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationLegacy}) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "subjectaccessreviews") {
			w.WriteHeader(http.StatusCreated)
			allowed := !strings.HasSuffix(r.URL.Path, "selfsubjectaccessreviews")
			_, _ = fmt.Fprintf(w, `{"apiVersion":"authorization.k8s.io/v1","status":{"allowed":%t}}`, allowed)
			return
		}
		w.WriteHeader(http.StatusForbidden)
		_ = json.NewEncoder(w).Encode(metav1.Status{TypeMeta: metav1.TypeMeta{Kind: "Status", APIVersion: "v1"}, Status: metav1.StatusFailure, Code: 403, Reason: metav1.StatusReasonForbidden, Message: "hunter2"})
	}))
	t.Cleanup(srv.Close)
	for _, recorded := range []bool{true, false} {
		handler := impersonationErrorCodes(func(ctx context.Context, _ string, _ mcpsdk.Request) (mcpsdk.Result, error) {
			var err error
			if recorded {
				var client *kubernetes.Clientset
				client, err = kubernetes.NewForConfig(k8s.UserRESTConfig(&rest.Config{Host: srv.URL}, &pkgauth.User{Username: "alice"}))
				if err != nil {
					t.Fatal(err)
				}
				_, err = client.CoreV1().Secrets("shop").Patch(ctx, "db", types.MergePatchType, []byte("{}"), metav1.PatchOptions{})
				if err == nil {
					t.Fatal("expected refusal")
				}
			} else {
				err = &apierrors.StatusError{ErrStatus: metav1.Status{Code: 403, Reason: metav1.StatusReason(k8s.ErrorCodeRadarCeiling), Message: k8s.RadarCeilingMessage + ": needs edit and secrets in shop."}}
			}
			clean := secretWriteError(ctx, fmt.Errorf("hunter2: %w", err), "patch", "shop", nil, nil, false)
			return &mcpsdk.CallToolResult{IsError: true, Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: clean.Error()}}}, nil
		})
		result, err := handler(context.Background(), "tools/call", nil)
		if err != nil {
			t.Fatal(err)
		}
		got := toolResultText(t, result.(*mcpsdk.CallToolResult))
		assertNoSecretValues(t, got)
		if strings.Contains(got, "error_code: radar_ceiling, needs: edit and secrets in shop") != recorded || strings.Contains(got, k8s.RadarCeilingMessage) != recorded {
			t.Errorf("recorded %v: %s", recorded, got)
		}
	}
}

func TestSecretWriteProtectedNamespace(t *testing.T) {
	const host = "http://127.0.0.1:1"
	t.Cleanup(k8s.SetTestProtectedNamespace(host, "radar"))
	user := &pkgauth.User{Username: "alice"}
	ctx := pkgauth.ContextWithUser(context.Background(), user)
	client, err := kubernetes.NewForConfig(k8s.UserRESTConfig(&rest.Config{Host: host}, user))
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.CoreV1().Secrets("radar").Patch(ctx, "db", types.MergePatchType, []byte("{}"), metav1.PatchOptions{})
	if !apierrors.IsForbidden(err) {
		t.Fatalf("expected a local refusal: %v", err)
	}
	for _, action := range []string{"patch", "apply", "create"} {
		got := secretWriteError(ctx, fmt.Errorf("hunter2: %w", err), action, "radar", nil, nil, false)
		if !apierrors.IsForbidden(got) || !k8s.IsBlockedRefusal(got.Error()) || !strings.Contains(got.Error(), "Helm or kubectl") {
			t.Errorf("%s: %v", action, got)
		}
		assertNoSecretValues(t, got.Error())
	}
}
