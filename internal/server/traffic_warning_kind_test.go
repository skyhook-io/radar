package server

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/traffic"
)

// The flows handler hand-builds its JSON payload, so a field the source sets can
// be silently dropped on the way out. WarningKind decides whether the client
// retries, and a dropped one is indistinguishable from a source that never set
// it — which means a permanent condition gets retried forever.
func TestTrafficFlowsPayloadKeepsWarningKind(t *testing.T) {
	response := &traffic.FlowsResponse{
		Source:      "beyla",
		Flows:       []traffic.Flow{},
		Warning:     "Beyla is not exporting dst.port and transport.",
		WarningKind: traffic.WarningPartial,
	}

	encoded, err := json.Marshal(trafficFlowsPayload(response, response.Flows, false))
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(encoded, &decoded); err != nil {
		t.Fatalf("unmarshal: %v", err)
	}

	if decoded["warning"] == "" || decoded["warning"] == nil {
		t.Fatal("warning missing from the payload")
	}
	if got := decoded["warningKind"]; got != traffic.WarningPartial {
		t.Errorf("warningKind = %v, want %q — the client cannot tell a permanent condition from a hiccup without it",
			got, traffic.WarningPartial)
	}

	// A source that sets no kind must not gain one: absent means transient, and
	// inventing a value here would change how existing sources are retried.
	plain := &traffic.FlowsResponse{Source: "caretta", Flows: []traffic.Flow{}, Warning: "port-forward not ready"}
	if _, ok := trafficFlowsPayload(plain, plain.Flows, false)["warningKind"]; ok {
		t.Error("warningKind should be absent when the source did not set one")
	}
}

// A partial-data warning describes the flows it arrived with. When namespace
// filtering removes all of them, it describes edges this user cannot see.
func TestTrafficFlowsPayloadDropsPartialWarningWhenFilteringRemovedEverything(t *testing.T) {
	response := &traffic.FlowsResponse{
		Source:      "beyla",
		Flows:       []traffic.Flow{{Source: traffic.Endpoint{Namespace: "other"}}},
		Warning:     "Beyla is not exporting dst.port and transport.",
		WarningKind: traffic.WarningPartial,
	}

	// Everything the source returned was filtered out.
	payload := trafficFlowsPayload(response, []traffic.Flow{}, false)
	if _, ok := payload["warning"]; ok {
		t.Errorf("warning should be dropped: it qualifies flows the user cannot see, got %q", payload["warning"])
	}

	// The source itself returned nothing: the warning is the explanation for the
	// empty result and must survive.
	empty := &traffic.FlowsResponse{
		Source:      "beyla",
		Flows:       []traffic.Flow{},
		Warning:     "Some traffic is not shown: Beyla reports it as direction=unknown on both sides.",
		WarningKind: traffic.WarningPartial,
	}
	if _, ok := trafficFlowsPayload(empty, []traffic.Flow{}, false)["warning"]; !ok {
		t.Error("an empty result needs its explanation kept")
	}

	// An incomplete warning means flows may be missing — a node the relay could
	// not reach — which may be exactly why this user sees none, so filtering
	// does not remove it.
	transient := &traffic.FlowsResponse{
		Source:      "hubble",
		Flows:       []traffic.Flow{{Source: traffic.Endpoint{Namespace: "other"}}},
		Warning:     "Traffic data is incomplete: Hubble Relay could not read flows from 1 node(s), so their traffic is missing.",
		WarningKind: traffic.WarningIncomplete,
	}
	if _, ok := trafficFlowsPayload(transient, []traffic.Flow{}, false)["warning"]; !ok {
		t.Error("a warning that flows may be missing must survive filtering")
	}

	// A failed fetch returns no flows at all, so nothing was filtered and the
	// warning is the whole answer.
	failed := &traffic.FlowsResponse{
		Source:      "beyla",
		Flows:       []traffic.Flow{},
		Warning:     "Failed to query Beyla metrics: connection refused",
		WarningKind: traffic.WarningTransient,
	}
	if _, ok := trafficFlowsPayload(failed, []traffic.Flow{}, false)["warning"]; !ok {
		t.Error("a failed fetch must keep its warning")
	}
}

// The flow list pairs a response with its request by orientation. It has to be
// told which orientation this server uses: inferring it from whichever records
// the window happens to hold lets a response hide an unanswered call.
func TestTrafficFlowsPayloadDeclaresResponseOrientation(t *testing.T) {
	payload := trafficFlowsPayload(&traffic.FlowsResponse{Source: "hubble"}, []traffic.Flow{}, false)
	if payload["l7ResponsesCallerOriented"] != true {
		t.Errorf("l7ResponsesCallerOriented = %v, want true", payload["l7ResponsesCallerOriented"])
	}
}

func TestTrafficFlowsPayloadCarriesCoverage(t *testing.T) {
	since := time.Now().Add(-90 * time.Second)
	payload := trafficFlowsPayload(&traffic.FlowsResponse{Source: "hubble", CoveredSince: &since, NodeFlowLimit: 1000,
		Flows: []traffic.Flow{{Source: traffic.Endpoint{Namespace: "other"}}}}, []traffic.Flow{}, false)
	if payload["coveredSince"] != &since || payload["nodeFlowLimit"] != 1000 {
		t.Errorf("coverage = %v / %v, want it kept even when filtering removed every flow", payload["coveredSince"], payload["nodeFlowLimit"])
	}
	if _, ok := trafficFlowsPayload(&traffic.FlowsResponse{Source: "hubble"}, nil, false)["coveredSince"]; ok {
		t.Error("coveredSince set for a window that was fully covered")
	}
}

// The note that flows may include other clusters' traffic goes with those flows.
// Kept after filtering removed all of them, it would sit on an empty map under
// a headline saying no traffic carries this cluster's label.
func TestTrafficFlowsPayloadDropsClusterNoteWhenFilteringRemovedEverything(t *testing.T) {
	note := &traffic.FlowsResponse{
		Source:      "caretta",
		Flows:       []traffic.Flow{{Source: traffic.Endpoint{Namespace: "other"}}},
		Warning:     "Radar couldn't work out which cluster this traffic comes from.",
		WarningKind: traffic.WarningCluster,
	}
	if _, ok := trafficFlowsPayload(note, []traffic.Flow{}, false)["warning"]; ok {
		t.Error("the mixed-clusters note should go with the flows it describes")
	}
	empty := &traffic.FlowsResponse{
		Source:              "caretta",
		Flows:               []traffic.Flow{},
		Warning:             "The metrics store has traffic, but none of it is labeled cluster=a.",
		WarningKind:         traffic.WarningCluster,
		WarningClusterScope: true,
	}
	payload := trafficFlowsPayload(empty, []traffic.Flow{}, false)
	if got := payload["warningKind"]; got != traffic.WarningCluster {
		t.Errorf("an empty map's cluster explanation must survive, got kind %v", got)
	}
	// The client links to the cluster-label docs only when this travels.
	if got := payload["warningClusterScope"]; got != true {
		t.Errorf("warningClusterScope = %v, want true", got)
	}
}

// The banner's "How to fix this" link is the only way a setup warning names
// its fix, so the docs link has to travel with the warning.
func TestTrafficFlowsPayloadKeepsWarningDocsURL(t *testing.T) {
	response := &traffic.FlowsResponse{
		Source:         "calico",
		Flows:          []traffic.Flow{},
		Warning:        "Calico isn't sending flows to Goldmane, so there is no traffic to show.",
		WarningKind:    traffic.WarningSetup,
		WarningDocsURL: "https://example.com/docs#run-the-setup-again",
	}
	if got := trafficFlowsPayload(response, response.Flows, false)["warningDocsUrl"]; got != response.WarningDocsURL {
		t.Errorf("warningDocsUrl = %v, want %q", got, response.WarningDocsURL)
	}
	plain := &traffic.FlowsResponse{Source: "caretta", Flows: []traffic.Flow{}, Warning: "port-forward not ready"}
	if _, ok := trafficFlowsPayload(plain, plain.Flows, false)["warningDocsUrl"]; ok {
		t.Error("warningDocsUrl should be absent when the source did not set one")
	}
}
