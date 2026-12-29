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

func TestNVSentinelQuarantineAndDrainOwnership(t *testing.T) {
	cases := []struct {
		name           string
		annotations    map[string]string
		labels         map[string]string
		wantQuarantine bool
		wantDrainOwned bool
	}{
		{name: "none"},
		{name: "empty value", annotations: map[string]string{"quarantineHealthEvent": "  "}},
		{name: "empty list", annotations: map[string]string{"quarantineHealthEvent": "[]"}},
		{name: "dry run", annotations: map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`, "quarantineHealthEventDryRun": "True"}},
		{name: "active quarantine", annotations: map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`}, wantQuarantine: true, wantDrainOwned: true},
		{name: "active draining", annotations: map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`}, labels: map[string]string{"dgxc.nvidia.com/nvsentinel-state": "draining"}, wantQuarantine: true, wantDrainOwned: true},
		{name: "drain-failed releases drain ownership", annotations: map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`}, labels: map[string]string{"dgxc.nvidia.com/nvsentinel-state": "drain-failed"}, wantQuarantine: true, wantDrainOwned: false},
		{name: "drain-stopped releases drain ownership", annotations: map[string]string{"quarantineHealthEvent": `{"checkName":"GpuMemWatch"}`}, labels: map[string]string{"dgxc.nvidia.com/nvsentinel-state": "drain-stopped"}, wantQuarantine: true, wantDrainOwned: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := NVSentinelQuarantineActive(tc.annotations); got != tc.wantQuarantine {
				t.Errorf("NVSentinelQuarantineActive = %v, want %v", got, tc.wantQuarantine)
			}
			if got := NVSentinelDrainOwned(tc.annotations, tc.labels); got != tc.wantDrainOwned {
				t.Errorf("NVSentinelDrainOwned = %v, want %v", got, tc.wantDrainOwned)
			}
		})
	}
}

func TestNVSentinelQuarantineTaints(t *testing.T) {
	taint := func(key, value string, effect corev1.TaintEffect) corev1.Taint {
		return corev1.Taint{Key: key, Value: value, Effect: effect}
	}
	carried := []corev1.Taint{
		taint("a", "true", corev1.TaintEffectNoSchedule), taint("own", "true", corev1.TaintEffectNoSchedule),
		taint("value", "good", corev1.TaintEffectNoSchedule), taint("effect", "true", corev1.TaintEffectNoExecute),
	}
	const applied = `[{"key":"a","value":"true","effect":"NoSchedule","preExisting":false},{"key":"own","value":"true","effect":"NoSchedule","preExisting":true},` +
		`{"key":"value","value":"bad","effect":"NoSchedule","preExisting":false},{"key":"effect","value":"true","effect":"NoSchedule","preExisting":false},` +
		`{"key":"gone","value":"true","effect":"NoSchedule","preExisting":false}]`
	const event = `[{"checkName":"GpuMemWatch"}]`
	for name, tt := range map[string]struct {
		event, applied, dryRun string
		want                   int
	}{
		"applied and carried": {event, applied, "", 1},
		"dry run":             {event, applied, "True", 0},
		"quarantine ended":    {"", applied, "", 0},
		"cordon only":         {event, "", "", 0},
		"unreadable":          {event, "{", "", 0},
	} {
		node := &corev1.Node{Spec: corev1.NodeSpec{Taints: carried}}
		node.Annotations = map[string]string{nvsentinelQuarantineAnnotation: tt.event, nvsentinelAppliedTaintsAnnotation: tt.applied, nvsentinelDryRunAnnotation: tt.dryRun}
		got := NVSentinelQuarantineTaints(node)
		if len(got) != tt.want || (tt.want == 1 && got[0].Key != "a") {
			t.Errorf("%s: %+v, want %d", name, got, tt.want)
		}
	}
}

func TestNVSentinelCordoned(t *testing.T) {
	record := func(set map[string]string) map[string]string {
		annotations := map[string]string{"quarantineHealthEvent": `[{"checkName":"GpuMemWatch"}]`, "quarantineHealthEventIsCordoned": "True"}
		for k, v := range set {
			annotations[k] = v
		}
		return annotations
	}
	for name, tt := range map[string]struct {
		annotations map[string]string
		schedulable bool
		want        bool
	}{
		"cordoned by NVSentinel":     {annotations: record(nil), want: true},
		"uncordoned since":           {annotations: record(nil), schedulable: true},
		"a person's cordon":          {},
		"quarantine by taint only":   {annotations: map[string]string{"quarantineHealthEvent": `[{"checkName":"GpuMemWatch"}]`}},
		"quarantine ended":           {annotations: record(map[string]string{"quarantineHealthEvent": "[]"})},
		"cordoned before NVSentinel": {annotations: record(map[string]string{"quarantineHealthEventCordonPreExisting": "True"})},
		"dry run":                    {annotations: record(map[string]string{"quarantineHealthEventDryRun": "True"})},
	} {
		node := &corev1.Node{Spec: corev1.NodeSpec{Unschedulable: !tt.schedulable}}
		node.Annotations = tt.annotations
		if got := NVSentinelCordoned(node); got != tt.want {
			t.Errorf("%s: %v, want %v", name, got, tt.want)
		}
	}
}
