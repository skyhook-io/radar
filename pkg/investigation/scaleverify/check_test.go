package scaleverify

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/skyhook-io/radar/pkg/investigation"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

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
				v.Observe("get_events", `{"namespace":"shop"}`, "New pods scheduled", "events", true)
				items = append(items, investigation.EvidenceItem{Ref: "events", Status: investigation.Linked, Role: investigation.RoleSymptom, Claim: "Scheduling events show both replacement pods were assigned to nodes."})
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
	t.Run("wait on a dependent job is an independent signal", func(t *testing.T) {
		v := Check{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid", Replicas: 5}
		v.Observe(wait.tool, wait.args, wait.result, wait.ref, true)
		v.Observe(read.tool, read.args, read.result, read.ref, true)
		v.Observe("wait_for", `{"kind":"Job","name":"order-import","namespace":"shop","condition":"complete"}`, "complete", "job", true)
		if !v.Assess([]investigation.EvidenceItem{
			{Status: investigation.Linked, Ref: read.ref}, {Status: investigation.Linked, Ref: wait.ref},
			{Status: investigation.Linked, Ref: "job", Role: investigation.RoleSymptom, Claim: "The blocked import job has now finished."},
		}).Supported {
			t.Fatal("a different resource's wait should qualify without replacing the scale rollout")
		}
	})
	t.Run("context reads preserve only consistent identity evidence", func(t *testing.T) {
		v := Check{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid", Replicas: 5, Since: time.Unix(1779999900, 0)}
		for _, s := range []*observation{wait, read} {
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
	const claim = "The consumer lag metric fell from 500 to 0 after scaling."
	for _, tc := range []struct {
		name, issue, claim string
		usable, supported  bool
	}{
		{"agent selected a queue metric", "", claim, true, true},
		{"missing explanation", "", "  ", true, false},
		{"unauthenticated observation", "", claim, false, false},
		{"detector agrees", "cleared", claim, true, true},
		{"clearance alone cannot support a broader claim", "cleared", "", true, false},
		{"detector disagrees", "active", claim, true, false},
		{"partial read", "unknown", claim, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := Check{Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid", Replicas: 5}
			if tc.issue != "" {
				v.OriginalIssue = &issuesapi.OriginalIssueObservation{Status: tc.issue}
			}
			v.Observe(wait.tool, wait.args, wait.result, wait.ref, true)
			v.Observe(read.tool, read.args, read.result, "first", true)
			v.Observe(read.tool, read.args, read.result, read.ref, true)
			v.Observe("query_prometheus", `{"query":"sum(kafka_consumergroup_lag)"}`, "lag = 0", "lag", tc.usable)
			items := []investigation.EvidenceItem{
				{Ref: read.ref, Status: investigation.Linked, Role: investigation.RoleSymptom, Claim: "Ready"},
				{Ref: wait.ref, Status: investigation.Linked, Role: investigation.RoleSymptom, Claim: "Complete"},
				{Ref: "first", Status: investigation.Linked, Role: investigation.RoleSymptom, Claim: "Ready"},
				{Ref: "lag", Status: investigation.Linked, Role: investigation.RoleSymptom, Claim: tc.claim},
			}
			if got := v.Assess(items); got.Supported != tc.supported {
				t.Fatalf("unexpected assessment %+v", got)
			}
			v.Observe(read.tool, read.args, "", "", false)
			if v.Assess(items).Supported {
				t.Fatal("failed retry retained positive evidence")
			}
		})
	}
}
