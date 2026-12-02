package k8s

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
)

// echoedCeilingText is what the API server sends back when a label value
// carries Radar's refusal text: its own validation error, quoting the value.
var echoedCeilingText = `Deployment.apps "web" is invalid: metadata.labels: Invalid value: "` + RadarCeilingMessage + `": a valid label must be 63 characters or less`

func mustClient(t *testing.T, cfg *rest.Config) kubernetes.Interface {
	t.Helper()
	client, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return client
}

func TestRadarRefusalReadsOnlyTheStatusReason(t *testing.T) {
	ceiling := &apierrors.StatusError{ErrStatus: metav1.Status{Code: http.StatusForbidden, Reason: metav1.StatusReason(ErrorCodeRadarCeiling), Message: "x"}}
	echo := &apierrors.StatusError{ErrStatus: metav1.Status{Code: http.StatusUnprocessableEntity, Reason: metav1.StatusReasonInvalid, Message: echoedCeilingText}}

	if _, _, ok := RadarRefusal(ceiling); ok {
		t.Fatal("legacy mode has no constrained transport, so nothing is its refusal")
	}
	setConstrained(t)
	if code, status, ok := RadarRefusal(ceiling); !ok || code != ErrorCodeRadarCeiling || status != http.StatusForbidden {
		t.Fatalf("ceiling = %q %d %v", code, status, ok)
	}
	if _, _, ok := RadarRefusal(echo); ok {
		t.Fatal("an echoed message is not a refusal")
	}
	if AccessReasonForError(echo) != ReasonCheckFailed {
		t.Fatalf("echo reason = %q", AccessReasonForError(echo))
	}
}

func TestImpersonationRefusalNeedsARecordedRefusal(t *testing.T) {
	serve := func(handler func(w http.ResponseWriter, r *http.Request)) {
		RecordImpersonationRefusals(http.HandlerFunc(handler)).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/api/x", nil))
	}

	// Legacy: nothing is recorded, so nothing is named.
	serve(func(w http.ResponseWriter, r *http.Request) {
		recordRefusal(r.Context(), ErrorCodeRadarCeiling, RadarCeilingMessage)
		if _, _, ok := ImpersonationRefusal(w, echoedCeilingText); ok {
			t.Fatal("legacy mode named a refusal")
		}
	})

	setConstrained(t)
	serve(func(w http.ResponseWriter, r *http.Request) {
		if _, _, ok := ImpersonationRefusal(w, echoedCeilingText); ok {
			t.Fatal("an echo with no recorded refusal was named")
		}
		message := RadarCeilingMessage + `: Radar isn't allowed to delete namespaces "shop".`
		recordRefusal(r.Context(), ErrorCodeRadarCeiling, message)
		if code, status, ok := ImpersonationRefusal(w, "failed to delete: "+message); !ok || code != ErrorCodeRadarCeiling || status != http.StatusForbidden {
			t.Fatalf("recorded ceiling = %q %d %v", code, status, ok)
		}
		if _, _, ok := ImpersonationRefusal(w, echoedCeilingText); ok {
			t.Fatal("a different message matched a recorded refusal")
		}
	})
}

func TestConstrainedTransportRecordsItsRefusals(t *testing.T) {
	setConstrained(t)
	srv := newCeilingAPIServer(t, map[string]bool{"get deployments shop": true, "get deployments payments": true}, map[string]bool{"delete namespaces shop": true, "get deployments shop": true})
	base := &rest.Config{Host: srv.URL, BearerToken: "radar-sa"}

	// The ceiling: recorded for the request that sent it, even through a
	// client called without that request's context, as Helm calls it.
	ctx := WithImpersonationRefusals(context.Background())
	cfg := BindImpersonationRefusals(ctx, UserRESTConfig(base, alice))
	client := mustClient(t, cfg)
	err := client.CoreV1().Namespaces().Delete(context.Background(), "shop", metav1.DeleteOptions{})
	if code, _, ok := ImpersonationRefusalInContext(ctx, "failed: "+err.Error()); !ok || code != ErrorCodeRadarCeiling {
		t.Fatalf("ceiling not recorded: %v", err)
	}

	// An unsupported identity, refused before sending.
	ctx = WithImpersonationRefusals(context.Background())
	masters := &pkgauth.User{Username: "root", Groups: []string{"system:masters"}}
	_, err = mustClient(t, UserRESTConfig(base, masters)).AppsV1().Deployments("shop").Get(ctx, "web", metav1.GetOptions{})
	if code, status, ok := ImpersonationRefusalInContext(ctx, err.Error()); !ok || code != ErrorCodeIdentityUnsupported || status != http.StatusForbidden {
		t.Fatalf("identity = %q %d %v (%v)", code, status, ok, err)
	}

	// A refusal the API server wrote is not Radar's.
	ctx = WithImpersonationRefusals(context.Background())
	_, err = mustClient(t, UserRESTConfig(base, alice)).AppsV1().Deployments("payments").Get(ctx, "web", metav1.GetOptions{})
	if err == nil {
		t.Fatal("expected a refusal")
	}
	if _, _, ok := ImpersonationRefusalInContext(ctx, err.Error()); ok {
		t.Fatalf("a refusal Radar didn't make was recorded: %v", err)
	}
}
