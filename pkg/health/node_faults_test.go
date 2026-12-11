package health

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	corev1 "k8s.io/api/core/v1"
)

func TestNodeFaultsSharedVectors(t *testing.T) {
	raw, err := os.ReadFile("testdata/node_faults.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Conditions []NodeFaultCondition `json:"conditions"`
		Vectors    []struct {
			Name   string      `json:"name"`
			Node   corev1.Node `json:"node"`
			Faults []NodeFault `json:"faults"`
		} `json:"vectors"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatal(err)
	}
	gotTable, _ := json.Marshal(NodeFaultConditions)
	wantTable, _ := json.Marshal(fixture.Conditions)
	if !bytes.Equal(gotTable, wantTable) {
		t.Fatalf("conditions in testdata/node_faults.json differ from NodeFaultConditions: got %s; want %s", gotTable, wantTable)
	}
	for _, v := range fixture.Vectors {
		t.Run(v.Name, func(t *testing.T) {
			got := NodeFaults(&v.Node)
			if got == nil {
				got = []NodeFault{}
			}
			for i := range got {
				got[i].Since = got[i].Since.UTC()
			}
			gotJSON, _ := json.Marshal(got)
			wantJSON, _ := json.Marshal(v.Faults)
			if !bytes.Equal(gotJSON, wantJSON) {
				t.Fatalf("got %s; want %s", gotJSON, wantJSON)
			}
		})
	}
}

func TestNodeFaultsEveryRow(t *testing.T) {
	seen := map[corev1.NodeConditionType]bool{}
	for _, row := range NodeFaultConditions {
		if seen[row.Type] {
			t.Fatalf("%s listed twice", row.Type)
		}
		seen[row.Type] = true
		if row.Level != LevelUnhealthy && row.Level != LevelDegraded {
			t.Fatalf("%s: level %q", row.Type, row.Level)
		}
		recovered := corev1.ConditionFalse
		if row.FaultStatus == corev1.ConditionFalse {
			recovered = corev1.ConditionTrue
		}
		for status, want := range map[corev1.ConditionStatus]int{row.FaultStatus: 1, recovered: 0, corev1.ConditionUnknown: 0} {
			node := &corev1.Node{Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: row.Type, Status: status, Reason: "R", Message: "M"}}}}
			got := NodeFaults(node)
			if len(got) != want {
				t.Fatalf("%s=%s: %d faults, want %d", row.Type, status, len(got), want)
			}
			if want == 1 && (got[0].Reason != "R" || got[0].Message != "M" || got[0].Source != row.Source) {
				t.Fatalf("%s: %+v", row.Type, got[0])
			}
		}
	}
}
