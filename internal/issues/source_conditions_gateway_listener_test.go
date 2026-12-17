package issues

import (
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

var gatewayGVR = schema.GroupVersionResource{Group: "gateway.networking.k8s.io", Version: "v1", Resource: "gateways"}

type listenerCond struct{ condType, status, reason, message string }

func cond(c listenerCond, generation int64) map[string]any {
	return map[string]any{
		"type": c.condType, "status": c.status, "reason": c.reason, "message": c.message,
		"observedGeneration": generation,
		"lastTransitionTime": time.Now().Add(-10 * time.Minute).UTC().Format(time.RFC3339),
	}
}

// gatewayWithListeners builds an Accepted, Programmed Gateway at generation 2
// whose listeners report the given conditions (observed at generation 2).
func gatewayWithListeners(listeners map[string][]listenerCond) *unstructured.Unstructured {
	var ls, spec []any
	for _, name := range []string{"http", "https", "admin"} {
		conds, ok := listeners[name]
		if !ok {
			continue
		}
		var cs []any
		for _, c := range conds {
			cs = append(cs, cond(c, 2))
		}
		ls = append(ls, map[string]any{"name": name, "conditions": cs})
		spec = append(spec, map[string]any{"name": name})
	}
	return &unstructured.Unstructured{Object: map[string]any{
		"metadata": map[string]any{"name": "edge", "namespace": "infra", "generation": int64(2)},
		"spec":     map[string]any{"listeners": spec},
		"status": map[string]any{
			"conditions": []any{
				cond(listenerCond{"Accepted", "True", "ListenersNotValid", ""}, 2),
				cond(listenerCond{"Programmed", "True", "Programmed", ""}, 2),
			},
			"listeners": ls,
		},
	}}
}

var badCert = listenerCond{"ResolvedRefs", "False", "InvalidCertificateRef", "secret infra/edge-tls not found"}

func TestGatewayListenerFailureRaisesIssueWhileGatewayIsProgrammed(t *testing.T) {
	gw := gatewayWithListeners(map[string][]listenerCond{
		"http":  {{"Accepted", "True", "Accepted", ""}, {"Programmed", "True", "Programmed", ""}},
		"https": {{"Accepted", "True", "Accepted", ""}, badCert, {"Programmed", "False", "Invalid", "listener is invalid"}},
	})
	got := detectGatewayConditionIssues(gatewayGVR, "Gateway", gw)
	if len(got) != 1 {
		t.Fatalf("want 1 issue, got %d: %+v", len(got), got)
	}
	if got[0].Reason != "ResolvedRefs: InvalidCertificateRef" {
		t.Errorf("reason = %q: the listener's cause, not its Programmed=False consequence", got[0].Reason)
	}
	if got[0].Message != "listener https: secret infra/edge-tls not found" {
		t.Errorf("message = %q", got[0].Message)
	}
}

func TestGatewayListenersWithTheSameFaultShareOneIssue(t *testing.T) {
	conflict := listenerCond{"Conflicted", "True", "HostnameConflict", "hostname conflicts with another listener"}
	gw := gatewayWithListeners(map[string][]listenerCond{
		"http":  {conflict},
		"https": {conflict},
		"admin": {badCert},
	})
	got := detectGatewayConditionIssues(gatewayGVR, "Gateway", gw)
	if len(got) != 2 {
		t.Fatalf("want 2 issues (one per fault), got %d: %+v", len(got), got)
	}
	reasons := map[string]string{}
	for _, iss := range got {
		reasons[iss.Reason] = iss.Message
	}
	if msg := reasons["Conflicted: HostnameConflict"]; !strings.HasPrefix(msg, "listeners http, https:") {
		t.Errorf("conflict message = %q", msg)
	}
	if _, ok := reasons["ResolvedRefs: InvalidCertificateRef"]; !ok {
		t.Errorf("missing the admin listener's issue: %v", reasons)
	}
}

func TestGatewayListenerConditionsThatAreNotFailuresStayQuiet(t *testing.T) {
	gw := gatewayWithListeners(map[string][]listenerCond{
		"http":  {{"Conflicted", "False", "NoConflicts", ""}, {"ResolvedRefs", "True", "ResolvedRefs", ""}},
		"https": {{"Programmed", "False", "Pending", "waiting for the controller"}},
	})
	if got := detectGatewayConditionIssues(gatewayGVR, "Gateway", gw); len(got) != 0 {
		t.Fatalf("want no issues, got %+v", got)
	}
}

func TestGatewayListenerConditionFromAnOlderGenerationIsIgnored(t *testing.T) {
	gw := gatewayWithListeners(map[string][]listenerCond{"https": {badCert}})
	listeners, _, _ := unstructured.NestedSlice(gw.Object, "status", "listeners")
	listeners[0].(map[string]any)["conditions"].([]any)[0].(map[string]any)["observedGeneration"] = int64(1)
	_ = unstructured.SetNestedSlice(gw.Object, listeners, "status", "listeners")
	if got := detectGatewayConditionIssues(gatewayGVR, "Gateway", gw); len(got) != 0 {
		t.Fatalf("a condition for generation 1 on a generation-2 Gateway must not raise, got %+v", got)
	}
}

func TestGatewayNotProgrammedIsNotRepeatedPerListener(t *testing.T) {
	gw := gatewayWithListeners(map[string][]listenerCond{
		"http": {{"Programmed", "False", "AddressNotAssigned", "no address"}},
	})
	_ = unstructured.SetNestedSlice(gw.Object, []any{
		cond(listenerCond{"Accepted", "True", "Accepted", ""}, 2),
		cond(listenerCond{"Programmed", "False", "AddressNotAssigned", "no address"}, 2),
	}, "status", "conditions")
	got := detectGatewayConditionIssues(gatewayGVR, "Gateway", gw)
	if len(got) != 1 || got[0].Reason != "Programmed: AddressNotAssigned" || strings.Contains(got[0].Message, "listener") {
		t.Fatalf("want only the Gateway-level issue, got %+v", got)
	}
}

func TestTransientGatewayProgrammedDoesNotHideAListenerFault(t *testing.T) {
	gw := gatewayWithListeners(map[string][]listenerCond{
		"http": {{"Programmed", "False", "Invalid", "listener is invalid"}},
	})
	_ = unstructured.SetNestedSlice(gw.Object, []any{
		cond(listenerCond{"Accepted", "True", "Accepted", ""}, 2),
		cond(listenerCond{"Programmed", "False", "Pending", "waiting"}, 2),
	}, "status", "conditions")
	got := detectGatewayConditionIssues(gatewayGVR, "Gateway", gw)
	if len(got) != 1 || got[0].Reason != "Programmed: Invalid" || got[0].Message != "listener http: listener is invalid" {
		t.Fatalf("want the listener's own issue, got %+v", got)
	}
}

func TestListenerRemovedFromTheSpecRaisesNothing(t *testing.T) {
	gw := gatewayWithListeners(map[string][]listenerCond{"https": {badCert}})
	_ = unstructured.SetNestedSlice(gw.Object, []any{map[string]any{"name": "http"}}, "spec", "listeners")
	if got := detectGatewayConditionIssues(gatewayGVR, "Gateway", gw); len(got) != 0 {
		t.Fatalf("status left for a removed listener must not raise, got %+v", got)
	}
}

func TestGroupedListenersWithAMissingTransitionHaveAPartialOnset(t *testing.T) {
	gw := gatewayWithListeners(map[string][]listenerCond{"http": {badCert}, "https": {badCert}})
	listeners, _, _ := unstructured.NestedSlice(gw.Object, "status", "listeners")
	delete(listeners[1].(map[string]any)["conditions"].([]any)[0].(map[string]any), "lastTransitionTime")
	_ = unstructured.SetNestedSlice(gw.Object, listeners, "status", "listeners")
	got := detectGatewayConditionIssues(gatewayGVR, "Gateway", gw)
	if len(got) != 1 {
		t.Fatalf("want 1 issue, got %+v", got)
	}
	if c := got[0].OnsetCoverage; c == nil || c.Known != 1 || c.Unknown != 1 {
		t.Errorf("onset coverage = %+v, want 1 known and 1 unknown", c)
	}
	if got[0].IssueTiming != "" {
		t.Errorf("timing %q claimed for a partly unknown onset", got[0].IssueTiming)
	}
}
