package scaleverify

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/investigation"
)

const zeroScaleMetric = `{"seriesCount":1,"series":[{"labels":{"deployment":"checkout","namespace":"shop"},"dataPoints":[{"timestamp":1780000000,"value":0}]}]}`

type observation struct{ tool, args, result, ref string }

func step(tool, args, result string) *observation {
	return &observation{tool, args, result, tool}
}

func TestGroundScaleAssessmentInControllerEvidence(t *testing.T) {
	for _, tc := range []struct {
		name, kind                           string
		want, spec, ready, total             int
		generation, waitGeneration, observed int
		met, symptom, healthy                bool
		omitWaitReplicas                     bool
	}{
		{"scale up still running", "Deployment", 5, 5, 3, 5, 7, 7, 7, false, true, false, false},
		{"requested and currently observed differ", "Deployment", 5, 3, 3, 3, 8, 7, 7, true, true, false, false},
		{"min ready seconds not met", "Deployment", 5, 5, 5, 5, 7, 7, 7, false, true, false, false},
		{"previous generation all zero", "Deployment", 0, 0, 0, 0, 7, 7, 6, true, true, false, false},
		{"two reads have different generations", "Deployment", 5, 5, 5, 5, 8, 7, 7, true, true, false, false},
		{"terminating replicas remain", "StatefulSet", 3, 3, 3, 4, 7, 7, 7, true, true, false, false},
		{"controller only", "Deployment", 5, 5, 5, 5, 7, 7, 7, true, false, false, false},
		{"confirmed and separate symptom", "Deployment", 5, 5, 5, 5, 7, 7, 7, true, true, true, false},
		{"zero confirmed and separate symptom", "StatefulSet", 0, 0, 0, 0, 7, 7, 7, true, true, true, false},
		{"Deployment wait without replicas stays unconfirmed", "Deployment", 5, 5, 5, 5, 7, 7, 7, true, true, false, true},
		{"StatefulSet wait without replicas stays unconfirmed", "StatefulSet", 3, 3, 3, 3, 7, 7, 7, true, true, false, true},
		{"Argo controller without wait replicas and separate symptom", "Rollout", 5, 5, 5, 5, 7, 7, 7, true, true, true, true},
		{"Argo controller still progressing without wait replicas", "Rollout", 5, 5, 5, 5, 7, 7, 7, false, true, false, true},
		{"Argo controller stale generation without wait replicas", "Rollout", 5, 5, 5, 5, 7, 7, 6, true, true, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			group, apiVersion := "apps", "apps/v1"
			if tc.kind == "Rollout" {
				group, apiVersion = "argoproj.io", "argoproj.io/v1alpha1"
			}
			want := int32(tc.want)
			v := Check{Group: group, Kind: tc.kind, Namespace: "shop", Name: "checkout", UID: "current-uid", Replicas: want, Since: time.Unix(1779999900, 0)}

			replicasJSON := fmt.Sprintf(`,"replicas":{"desired":%d,"ready":%d}`, tc.spec, tc.ready)
			if tc.omitWaitReplicas {
				replicasJSON = ""
			}
			wait := step("wait_for", fmt.Sprintf(`{"group":%q,"kind":%q,"name":"checkout","namespace":"shop","uid":"current-uid","condition":"rollout"}`, group, tc.kind), fmt.Sprintf(`{"apiVersion":%q,"kind":%q,"name":"checkout","namespace":"shop","condition":"rollout","state":%q,"objects":[{"name":"checkout","uid":"current-uid","met":%v,"generation":%d,"observedGeneration":%q%s}]}`, apiVersion, tc.kind, map[bool]string{true: "met", false: "waiting"}[tc.met], tc.met, tc.waitGeneration, fmt.Sprint(tc.observed), replicasJSON))
			s := step("get_resource", fmt.Sprintf(`{"group":%q,"kind":%q,"name":"checkout","namespace":"shop","include":"identity"}`, group, tc.kind), fmt.Sprintf(`{"resource":{"kind":%q,"apiVersion":%q,"metadata":{"name":"checkout","namespace":"shop"},"spec":{"replicas":%d},"status":{"replicas":%d,"readyReplicas":%d}},"identity":{"uid":"current-uid","resourceVersion":"13","generation":%d}}`, tc.kind, apiVersion, tc.spec, tc.total, tc.ready, tc.generation))

			v.Observe(wait.tool, wait.args, wait.result, wait.ref, true)
			v.Observe(s.tool, s.args, s.result, s.ref, true)
			items := []investigation.EvidenceItem{{Ref: s.ref, Status: investigation.Linked, Role: investigation.RoleContext}, {Ref: wait.ref, Status: investigation.Linked, Role: investigation.RoleContext}}
			if tc.symptom {
				args, _ := json.Marshal(map[string]string{"query": fmt.Sprintf(`http_errors{namespace="shop",%s="checkout"}`, strings.ToLower(tc.kind))})
				metrics := step("query_prometheus", string(args), zeroScaleMetric)
				v.Observe(metrics.tool, metrics.args, metrics.result, metrics.ref, true)
				items = append(items, investigation.EvidenceItem{Ref: metrics.ref, Status: investigation.Linked, Role: investigation.RoleSymptom})
			}
			got := v.Assess(items)
			if tc.healthy != got.Supported || got.ReadRef != s.ref {
				t.Fatalf("unexpected assessment %+v", got)
			}
			if !tc.healthy && (!got.Inconclusive.Inconclusive || len(got.Inconclusive.Evidence) == 0 || got.Inconclusive.Evidence[0].Ref != s.ref) {
				t.Fatalf("missing downgrade evidence %+v", got)
			}
		})
	}
}

func TestScaleVerificationCapturedResponses(t *testing.T) {

	fixture := func(name string) string {
		b, err := os.ReadFile("testdata/healthy-" + name + ".json")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	read := step("get_resource", `{"kind":"Deployment","namespace":"shop","name":"checkout","include":"identity"}`, fixture("read"))
	wait := step("wait_for", `{"kind":"Deployment","namespace":"shop","name":"checkout","uid":"uid","condition":"rollout"}`, fixture("wait"))
	logs := step("get_workload_logs", `{"kind":"deployment","namespace":"shop","name":"checkout"}`, `{"pods":1,"logs":[{"pod":"checkout-1","logs":{"lines":["2026-05-28T20:25:30.702Z GET / 200"]}}]}`)
	other := step("get_events", `{"namespace":"shop","name":"checkout-old"}`, "no events")
	metricArgs := `{"query":"sum(rate(requests{namespace=\"shop\",deployment=\"checkout\",code=~\"5..\"}[5m]))"}`
	issuesArgs := `{"namespace":"shop"}`
	logArgs := `{"name":"checkout","namespace":"shop"}`
	t.Run("context reads preserve only consistent identity evidence", func(t *testing.T) {
		v := Check{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid", Replicas: 5, Since: time.Unix(1779999900, 0)}
		for _, s := range []*observation{wait, read, logs} {
			v.Observe(s.tool, s.args, s.result, s.ref, true)
		}
		const args = `{"name":"checkout","namespace":"shop","kind":"Deployment","context":"none"}`
		var body struct{ Resource json.RawMessage }
		if err := json.Unmarshal([]byte(read.result), &body); err != nil {
			t.Fatal(err)
		}
		bare := string(body.Resource)
		v.Observe(read.tool, args, bare, "more-context", true)
		if v.readRef != read.ref || v.readGeneration != 7 {
			t.Fatal("context read erased or replaced the cited identity")
		}
		v.Observe(read.tool, args, strings.Replace(bare, `"readyReplicas":5`, `"readyReplicas":4`, 1), "regression", true)
		if v.readRef != "" || v.readGeneration != 0 {
			t.Fatal("readiness regression left the previous read valid")
		}
	})
	for _, tc := range []struct {
		name                           string
		symptom                        *observation
		skipRead, failedLater, healthy bool
	}{
		{"bound", logs, false, false, true},
		{"zero measured", step("query_prometheus", metricArgs, zeroScaleMetric), false, false, true},
		{"earlier incident window", step("query_prometheus", `{"type":"range","end":"2026-05-01T12:00:00Z",`+metricArgs[1:], zeroScaleMetric), false, false, false},
		{"stale last point", step("query_prometheus", metricArgs, strings.Replace(zeroScaleMetric, "1780000000", "1779999000", 1)), false, false, false},
		{"absent 5xx series", step("query_prometheus", metricArgs, `{"seriesCount":0,"series":[]}`), false, false, false},
		{"partial metrics", step("query_prometheus", metricArgs, `{"partial":true,`+zeroScaleMetric[1:]), false, false, false},
		{"missing latest sample", step("query_prometheus", metricArgs, `{"seriesCount":1,"series":[{"dataPoints":[{"value":1},{"value":null}]}]}`), false, false, false},
		{"plural workload", step("get_workload_logs", `{"namespace":"shop","name":"checkout","kind":"deployments"}`, logs.result), false, false, true},
		{"success-only grep", step("get_workload_logs", `{"namespace":"shop","name":"checkout","grep":"200"}`, logs.result), false, false, false},
		{"only pre-scale logs", step("get_workload_logs", logArgs, `{"logs":[{"logs":{"lines":["2026-05-28T20:24:59Z GET / 200"]}}]}`), false, false, false},
		{"undated logs", step("get_workload_logs", logArgs, `{"logs":[{"logs":{"lines":["GET / 200"]}}]}`), false, false, false},
		{"empty current logs", step("get_workload_logs", logArgs, `{"logs":[{"logs":{"lines":[]}}]}`), false, false, false},
		{"read error", step("get_workload_logs", logArgs, `{"logs":[{"error":"no access"},{"logs":{"lines":["2026-05-28T20:25:30Z ready"]}}]}`), false, false, false},
		{"complete namespace", step("issues", issuesArgs, `{"issues":[],"total":0,"total_matched":0}`), false, false, true},
		{"missing coverage", step("issues", issuesArgs, `{"issues":[]}`), false, false, false},
		{"partial namespace", step("issues", issuesArgs, `{"issues":[{"name":"other"}],"total":1,"total_matched":5}`), false, false, false},
		{"unchecked sources", step("issues", issuesArgs, `{"issues":[],"total":0,"total_matched":0,"unchecked_sources":[{"source":"condition"}]}`), false, false, false},
		{"filtered", step("issues", `{"namespace":"shop","filter":"name == 'other'"}`, `{"issues":[],"total":0,"total_matched":0}`), false, false, false},
		{"other target", other, false, false, false},
		{"missing read", logs, true, false, false},
		{"stale read", logs, false, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := Check{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid", Replicas: 5, Since: time.Unix(1779999900, 0)}
			for _, s := range []*observation{wait, read, tc.symptom} {
				if s != read || !tc.skipRead {
					v.Observe(s.tool, s.args, s.result, s.ref, true)
				}
			}
			if tc.failedLater {
				v.Observe(read.tool, read.args, "", "next-read", false)
			}
			got := v.Assess([]investigation.EvidenceItem{
				{Ref: read.ref, Status: investigation.Linked}, {Ref: wait.ref, Status: investigation.Linked}, {Ref: tc.symptom.ref, Status: investigation.Linked, Role: investigation.RoleSymptom},
			})
			if got.Supported != tc.healthy {
				t.Fatalf("unexpected assessment %+v", got)
			}
		})
	}
}

func TestScaleVerificationRolloutLogs(t *testing.T) {
	v := Check{Group: "argoproj.io", Kind: "Rollout", Namespace: "shop", Name: "checkout", UID: "uid", Since: time.Unix(1779999900, 0)}
	v.Observe("get_workload_logs", `{"kind":"rollouts","name":"checkout","namespace":"shop"}`, `{"logs":[{"logs":{"lines":["2026-05-28T20:25:30Z queue drained"]}}]}`, "logs", true)
	if !v.symptoms["logs"] {
		t.Fatal("lost a supported plural Rollout log request")
	}
}

func TestScaleVerificationRejectsUnrelatedMetrics(t *testing.T) {
	for _, query := range []string{
		`errors{namespace="shop",deployment="checkout"} offset 1h`,
		`errors{namespace="shop",deployment="checkout"} @ 1700000000`,
		`errors{namespace="shop",deployment="checkout"} @ start()`,
		`max_over_time(errors{namespace="shop",deployment="checkout"}[5m:] offset 1h)`,
		`errors{namespace!="shop",deployment="checkout"}`,
		`errors{namespace="shop",deployment="checkout"} or errors{namespace="other"}`,
		`errors{namespace="shop",team="checkout"}`,
	} {
		v := Check{Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid", Since: time.Unix(1779999900, 0)}
		args, _ := json.Marshal(map[string]string{"query": query})
		sample := step("query_prometheus", string(args), zeroScaleMetric)
		v.Observe(sample.tool, sample.args, sample.result, sample.ref, true)
		if len(v.symptoms) != 0 {
			t.Errorf("accepted %s", query)
		}
	}
}
