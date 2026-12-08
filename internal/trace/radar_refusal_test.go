package trace

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	pkgauth "github.com/skyhook-io/radar/pkg/auth"
	"github.com/skyhook-io/radar/pkg/probe"
)

// A probe Radar's ceiling refused never reached the workload, so its route
// must not read as unreachable.
func TestRadarRefusedProbeLeavesTheRouteUntested(t *testing.T) {
	pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{Mode: pkgauth.ImpersonationConstrained})
	t.Cleanup(func() { pkgauth.SetImpersonationConfig(pkgauth.ImpersonationConfig{}) })
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		fmt.Fprintf(w, `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"Not enabled for Radar on this cluster: needs operate in payments.","reason":%q,"code":403}`, pkgauth.RadarCeilingErrorCode)
	}))
	defer srv.Close()
	client, err := kubernetes.NewForConfig(&rest.Config{Host: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	refused := probe.ServiceProxy(context.Background(), client, "payments", "checkout", 80, "/", probe.VantageLocal)
	r, _ := routeFromProbes("r", "checkout:80", []probe.Result{refused}, false)
	if r.Outcome == OutcomeUnreachable || len(r.ByVantage) != 0 {
		t.Fatalf("a refused probe condemned the route: outcome %q, vantages %+v", r.Outcome, r.ByVantage)
	}
}
