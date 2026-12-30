package k8s

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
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
		recordRefusal(r.Context(), refusalRecord{code: ErrorCodeRadarCeiling, message: RadarCeilingMessage})
		if _, ok := ImpersonationRefusal(w, echoedCeilingText); ok {
			t.Fatal("legacy mode named a refusal")
		}
	})

	setConstrained(t)
	serve(func(w http.ResponseWriter, r *http.Request) {
		if _, ok := ImpersonationRefusal(w, echoedCeilingText); ok {
			t.Fatal("an echo with no recorded refusal was named")
		}
		message := RadarCeilingMessage + ": needs operate in shop."
		recordRefusal(r.Context(), refusalRecord{code: ErrorCodeRadarCeiling, message: message, need: &CeilingNeed{Capabilities: []string{"operate"}, Namespace: "shop"}})
		if refusal, ok := ImpersonationRefusal(w, "failed to restart: "+message); !ok || refusal.Code != ErrorCodeRadarCeiling || refusal.Status != http.StatusForbidden || refusal.Need == nil || refusal.Need.String() != "operate in shop" {
			t.Fatalf("recorded ceiling = %+v %v", refusal, ok)
		}
		if _, ok := ImpersonationRefusal(w, echoedCeilingText); ok {
			t.Fatal("a different message matched a recorded refusal")
		}
	})
}

func TestConstrainedTransportRecordsItsRefusals(t *testing.T) {
	setConstrained(t)
	srv := newCeilingAPIServer(t, map[string]bool{"get deployments shop": true, "get deployments payments": true}, map[string]bool{"delete namespaces shop": true, "get deployments shop": true, "delete deployments payments": true})
	base := &rest.Config{Host: srv.URL, BearerToken: "radar-sa"}

	// The ceiling: recorded for the request that sent it, even through a
	// client called without that request's context, as Helm calls it.
	ctx := WithImpersonationRefusals(context.Background())
	cfg := BindImpersonationRefusals(ctx, UserRESTConfig(base, alice))
	client := mustClient(t, cfg)
	err := client.CoreV1().Namespaces().Delete(context.Background(), "shop", metav1.DeleteOptions{})
	if refusal, ok := ImpersonationRefusalInContext(ctx, "failed: "+err.Error()); !ok || refusal.Code != ErrorCodeRadarCeiling {
		t.Fatalf("ceiling not recorded: %v", err)
	}

	// A refusal a grant can fix names the capability and namespace, in the
	// message, the Status details and the record.
	ctx = WithImpersonationRefusals(context.Background())
	err = mustClient(t, UserRESTConfig(base, alice)).AppsV1().Deployments("payments").Delete(ctx, "web", metav1.DeleteOptions{})
	if err == nil || !strings.Contains(err.Error(), RadarCeilingMessage+": needs edit in payments.") {
		t.Fatalf("ceiling message = %v", err)
	}
	if n, ok := RadarCeilingNeed(err); !ok || n.String() != "edit in payments" {
		t.Fatalf("RadarCeilingNeed = %+v %v", n, ok)
	}
	if refusal, ok := ImpersonationRefusalInContext(ctx, err.Error()); !ok || refusal.Need == nil || refusal.Need.String() != "edit in payments" {
		t.Fatalf("recorded need = %+v %v", refusal, ok)
	}

	// An unsupported identity, refused before sending.
	ctx = WithImpersonationRefusals(context.Background())
	masters := &pkgauth.User{Username: "root", Groups: []string{"system:masters"}}
	_, err = mustClient(t, UserRESTConfig(base, masters)).AppsV1().Deployments("shop").Get(ctx, "web", metav1.GetOptions{})
	if refusal, ok := ImpersonationRefusalInContext(ctx, err.Error()); !ok || refusal.Code != ErrorCodeIdentityUnsupported || refusal.Status != http.StatusForbidden {
		t.Fatalf("identity = %+v %v (%v)", refusal, ok, err)
	}

	// A refusal the API server wrote is not Radar's.
	ctx = WithImpersonationRefusals(context.Background())
	_, err = mustClient(t, UserRESTConfig(base, alice)).AppsV1().Deployments("payments").Get(ctx, "web", metav1.GetOptions{})
	if err == nil {
		t.Fatal("expected a refusal")
	}
	if _, ok := ImpersonationRefusalInContext(ctx, err.Error()); ok {
		t.Fatalf("a refusal Radar didn't make was recorded: %v", err)
	}
}
