package resourceactions

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

type typedReviewFixturePair struct {
	Preview TypedReviewPreview       `json:"preview"`
	Execute TypedReviewExecuteResult `json:"execute"`
}

type typedReviewFixtureSet struct {
	Rollback typedReviewFixturePair `json:"rollback"`
	Trigger  typedReviewFixturePair `json:"trigger"`
	Evict    typedReviewFixturePair `json:"evict"`
}

func representativeTypedFixtures(t *testing.T) typedReviewFixtureSet {
	t.Helper()

	rollbackTarget := ReviewedTarget{
		Group:           "apps",
		Kind:            "Deployment",
		Namespace:       "shop",
		Name:            "checkout",
		UID:             "deploy-uid-1",
		ResourceVersion: "412",
		Generation:      7,
	}
	rollbackDigest := "sha256:" + strings.Repeat("a", 64)
	rollbackPreview, err := NewTypedReviewPreview(
		ActionDeploymentRollback,
		rollbackTarget,
		strings.Repeat("1", 64),
		DeploymentRollbackPreviewChange{
			Revision:       5,
			ReplicaSetName: "checkout-6f8b9c7d5",
			ReplicaSetUID:  "rs-uid-5",
			TemplateDigest: rollbackDigest,
			ChangedPaths: []string{
				"spec.template.spec.containers[name=checkout].image",
				`metadata.annotations["kubernetes.io/change-cause"]`,
			},
		},
	)
	if err != nil {
		t.Fatalf("NewTypedReviewPreview(rollback): %v", err)
	}
	rollbackExec, err := NewTypedReviewExecuteResult(
		ActionDeploymentRollback,
		rollbackTarget,
		DeploymentRollbackResult{
			Revision:        5,
			ReplicaSetName:  "checkout-6f8b9c7d5",
			ReplicaSetUID:   "rs-uid-5",
			TemplateDigest:  rollbackDigest,
			ResourceVersion: "419",
			Generation:      8,
		},
	)
	if err != nil {
		t.Fatalf("NewTypedReviewExecuteResult(rollback): %v", err)
	}

	triggerTarget := ReviewedTarget{
		Group:           "batch",
		Kind:            "CronJob",
		Namespace:       "shop",
		Name:            "nightly-reconcile",
		UID:             "cj-uid-2",
		ResourceVersion: "88",
		Generation:      3,
	}
	triggerDigest := "sha256:" + strings.Repeat("b", 64)
	triggerPreview, err := NewTypedReviewPreview(
		ActionCronJobTrigger,
		triggerTarget,
		strings.Repeat("2", 64),
		CronJobTriggerPreviewChange{
			JobName:       "nightly-reconcile-manual-7f9k2",
			PayloadDigest: triggerDigest,
		},
	)
	if err != nil {
		t.Fatalf("NewTypedReviewPreview(trigger): %v", err)
	}
	triggerExec, err := NewTypedReviewExecuteResult(
		ActionCronJobTrigger,
		triggerTarget,
		CronJobTriggerResult{
			JobNamespace:  "shop",
			JobName:       "nightly-reconcile-manual-7f9k2",
			JobUID:        "job-uid-99",
			PayloadDigest: triggerDigest,
		},
	)
	if err != nil {
		t.Fatalf("NewTypedReviewExecuteResult(trigger): %v", err)
	}

	evictTarget := ReviewedTarget{
		Group:           "",
		Kind:            "Pod",
		Namespace:       "shop",
		Name:            "checkout-6f8b9c7d5-x9z2k",
		UID:             "pod-uid-3",
		ResourceVersion: "1205",
	}
	evictPreview, err := NewTypedReviewPreview(
		ActionPodEvict,
		evictTarget,
		strings.Repeat("3", 64),
		PodEvictPreviewChange{
			Controller: PodControllerRef{Kind: "ReplicaSet", Name: "checkout-6f8b9c7d5"},
			NodeName:   "ip-10-0-1-42.ec2.internal",
			Disruption: &PodDisruptionContext{
				PodDisruptionBudgets: []string{"checkout-pdb"},
			},
		},
	)
	if err != nil {
		t.Fatalf("NewTypedReviewPreview(evict): %v", err)
	}
	evictExec, err := NewTypedReviewExecuteResult(
		ActionPodEvict,
		evictTarget,
		PodEvictResult{
			Accepted: true,
		},
	)
	if err != nil {
		t.Fatalf("NewTypedReviewExecuteResult(evict): %v", err)
	}

	return typedReviewFixtureSet{
		Rollback: typedReviewFixturePair{Preview: rollbackPreview, Execute: rollbackExec},
		Trigger:  typedReviewFixturePair{Preview: triggerPreview, Execute: triggerExec},
		Evict:    typedReviewFixturePair{Preview: evictPreview, Execute: evictExec},
	}
}

func TestTypedReviewFixtureAgreement(t *testing.T) {
	want := representativeTypedFixtures(t)
	wantBytes, err := json.MarshalIndent(want, "", "  ")
	if err != nil {
		t.Fatalf("MarshalIndent: %v", err)
	}
	wantBytes = append(wantBytes, '\n')

	gotBytes, err := os.ReadFile("testdata/typed_review_fixtures.json")
	if err != nil {
		t.Fatalf("ReadFile fixture: %v", err)
	}
	if !bytes.Equal(gotBytes, wantBytes) {
		t.Fatalf("testdata/typed_review_fixtures.json does not match Go-marshalled representative values\ngot:\n%s\nwant:\n%s", gotBytes, wantBytes)
	}

	// Decode every pair through the strict top-level decoders and verify concrete types.
	var rawSet map[string]struct {
		Preview json.RawMessage `json:"preview"`
		Execute json.RawMessage `json:"execute"`
	}
	if err := json.Unmarshal(gotBytes, &rawSet); err != nil {
		t.Fatalf("Unmarshal raw fixture set: %v", err)
	}

	for name, pair := range rawSet {
		t.Run(name, func(t *testing.T) {
			prevEnv, prevChange, err := DecodeTypedReviewPreview(pair.Preview)
			if err != nil {
				t.Fatalf("DecodeTypedReviewPreview(%s): %v", name, err)
			}
			execEnv, execRes, err := DecodeTypedReviewExecuteResult(pair.Execute)
			if err != nil {
				t.Fatalf("DecodeTypedReviewExecuteResult(%s): %v", name, err)
			}
			if prevEnv.ActionID != execEnv.ActionID || prevEnv.Target != execEnv.Target {
				t.Fatalf("preview/execute envelope mismatch: prev=%+v exec=%+v", prevEnv, execEnv)
			}
			switch prevEnv.ActionID {
			case ActionDeploymentRollback:
				c := prevChange.(DeploymentRollbackPreviewChange)
				r := execRes.(DeploymentRollbackResult)
				if c.Revision != r.Revision || c.ReplicaSetUID != r.ReplicaSetUID || c.TemplateDigest != r.TemplateDigest {
					t.Fatalf("rollback preview/result mismatch: %+v vs %+v", c, r)
				}
			case ActionCronJobTrigger:
				c := prevChange.(CronJobTriggerPreviewChange)
				r := execRes.(CronJobTriggerResult)
				if c.JobName != r.JobName || c.PayloadDigest != r.PayloadDigest || r.JobNamespace != execEnv.Target.Namespace {
					t.Fatalf("trigger preview/result mismatch: %+v vs %+v", c, r)
				}
			case ActionPodEvict:
				c := prevChange.(PodEvictPreviewChange)
				if c.Controller.Kind == "" || c.Controller.Name == "" {
					t.Fatalf("evict preview missing required controller: %+v", c)
				}
				r := execRes.(PodEvictResult)
				if !r.Accepted {
					t.Fatalf("evict result invalid: %+v", r)
				}
			default:
				t.Fatalf("unexpected actionId %q", prevEnv.ActionID)
			}
		})
	}
}

func TestTypedActionParametersValidation(t *testing.T) {
	now := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	rollbackSpec, ok := LookupByID(ActionDeploymentRollback)
	if !ok {
		t.Fatal("missing rollback spec")
	}
	for _, execute := range []bool{false, true} {
		got, err := DecodeReviewedParameters(rollbackSpec, json.RawMessage(`{"revision":3}`), execute, now)
		if err != nil || got != (RollbackParams{Revision: 3}) {
			t.Fatalf("rollback execute=%v valid revision: got %+v, err %v", execute, got, err)
		}
		for _, bad := range []string{``, `null`, `{}`, `{"revision":0}`, `{"revision":-2}`, `{"revision":null}`, `{"revision":"3"}`, `{"revision":3,"extra":1}`, `{"revision":1,"revision":2}`} {
			if _, err := DecodeReviewedParameters(rollbackSpec, json.RawMessage(bad), execute, now); err == nil {
				t.Errorf("rollback execute=%v accepted %s", execute, bad)
			}
		}
	}

	triggerSpec, ok := LookupByID(ActionCronJobTrigger)
	if !ok {
		t.Fatal("missing trigger spec")
	}
	if got, err := DecodeReviewedParameters(triggerSpec, nil, false, now); err != nil || got != (NoParams{}) {
		t.Fatalf("trigger preview with no params: got %+v, err %v", got, err)
	}
	for _, bad := range []string{`{}`, `null`, `{"jobName":"nightly-manual-1"}`} {
		if _, err := DecodeReviewedParameters(triggerSpec, json.RawMessage(bad), false, now); err == nil {
			t.Errorf("trigger preview accepted %s", bad)
		}
	}
	if got, err := DecodeReviewedParameters(triggerSpec, json.RawMessage(`{"jobName":"nightly-manual-7f9k2"}`), true, now); err != nil || got != (CronJobTriggerExecuteParams{JobName: "nightly-manual-7f9k2"}) {
		t.Fatalf("trigger execute valid jobName: got %+v, err %v", got, err)
	}
	tooLong := strings.Repeat("a", MaxTriggerJobNameLength+1)
	for _, bad := range []string{
		``,
		`null`,
		`{}`,
		`{"jobName":""}`,
		`{"jobName":" nightly-1"}`,
		`{"jobName":"UpperCase"}`,
		`{"jobName":"-leading-dash"}`,
		`{"jobName":"trailing-dash-"}`,
		`{"jobName":"two..dots"}`,
		`{"jobName":"` + tooLong + `"}`,
		`{"jobName":"nightly-1","provenance":"unused"}`,
	} {
		if _, err := DecodeReviewedParameters(triggerSpec, json.RawMessage(bad), true, now); err == nil {
			t.Errorf("trigger execute accepted %s", bad)
		}
	}

	evictSpec, ok := LookupByID(ActionPodEvict)
	if !ok {
		t.Fatal("missing evict spec")
	}
	for _, execute := range []bool{false, true} {
		if got, err := DecodeReviewedParameters(evictSpec, nil, execute, now); err != nil || got != (NoParams{}) {
			t.Fatalf("evict execute=%v with no params: got %+v, err %v", execute, got, err)
		}
		for _, bad := range []string{`{}`, `null`, `{"gracePeriodSeconds":10}`} {
			if _, err := DecodeReviewedParameters(evictSpec, json.RawMessage(bad), execute, now); err == nil {
				t.Errorf("evict execute=%v accepted %s", execute, bad)
			}
		}
	}
}

func TestTypedReviewRejectsInvalidEnvelopesAndPayloads(t *testing.T) {
	fixtures := representativeTypedFixtures(t)
	validRollbackPreview, _ := json.Marshal(fixtures.Rollback.Preview)
	validEvictExec, _ := json.Marshal(fixtures.Evict.Execute)

	// Unknown field on envelope or payload rejected.
	if _, _, err := DecodeTypedReviewPreview([]byte(strings.Replace(string(validRollbackPreview), `"reviewToken"`, `"extra":1,"reviewToken"`, 1))); err == nil {
		t.Error("DecodeTypedReviewPreview accepted unknown envelope field")
	}
	if _, _, err := DecodeTypedReviewPreview([]byte(strings.Replace(string(validRollbackPreview), `"revision":5`, `"revision":5,"rawTemplate":"secret"`, 1))); err == nil {
		t.Error("DecodeTypedReviewPreview accepted unknown change field")
	}

	// Scalar actionId rejected on typed preview envelope.
	if _, _, err := DecodeTypedReviewPreview([]byte(strings.Replace(string(validRollbackPreview), string(ActionDeploymentRollback), string(ActionDeploymentScale), 1))); err == nil {
		t.Error("DecodeTypedReviewPreview accepted scalar actionId")
	}

	// Evict result with accepted:false or legacy duplicate podUID rejected.
	if _, _, err := DecodeTypedReviewExecuteResult([]byte(strings.Replace(string(validEvictExec), `"accepted":true`, `"accepted":false`, 1))); err == nil {
		t.Error("DecodeTypedReviewExecuteResult accepted evict accepted=false")
	}
	if _, _, err := DecodeTypedReviewExecuteResult([]byte(strings.Replace(string(validEvictExec), `"accepted":true`, `"podUID":"pod-uid-3","accepted":true`, 1))); err == nil {
		t.Error("DecodeTypedReviewExecuteResult accepted legacy podUID on PodEvictResult")
	}

	// Evict preview without required controller or with nil podDisruptionBudgets or blank nodeName rejected.
	if _, err := NewTypedReviewPreview(ActionPodEvict, fixtures.Evict.Preview.Target, strings.Repeat("3", 64), PodEvictPreviewChange{}); err == nil {
		t.Error("NewTypedReviewPreview accepted evict preview without controller")
	}
	if _, err := NewTypedReviewPreview(ActionPodEvict, fixtures.Evict.Preview.Target, strings.Repeat("3", 64), PodEvictPreviewChange{
		Controller: PodControllerRef{Kind: "ReplicaSet", Name: "web"},
		NodeName:   "   ",
	}); err == nil {
		t.Error("NewTypedReviewPreview accepted evict preview with whitespace nodeName")
	}
	if _, err := NewTypedReviewPreview(ActionPodEvict, fixtures.Evict.Preview.Target, strings.Repeat("3", 64), PodEvictPreviewChange{
		Controller: PodControllerRef{Kind: "ReplicaSet", Name: "web"},
		Disruption: &PodDisruptionContext{},
	}); err == nil {
		t.Error("NewTypedReviewPreview accepted evict preview with nil podDisruptionBudgets")
	}
	// Checked zero matching PDBs is valid when explicitly represented as empty slice.
	if _, err := NewTypedReviewPreview(ActionPodEvict, fixtures.Evict.Preview.Target, strings.Repeat("3", 64), PodEvictPreviewChange{
		Controller: PodControllerRef{Kind: "ReplicaSet", Name: "web"},
		Disruption: &PodDisruptionContext{PodDisruptionBudgets: []string{}},
	}); err != nil {
		t.Errorf("NewTypedReviewPreview rejected checked zero-PDB disruption context: %v", err)
	}

	// Mismatched Go concrete type rejected by constructors.
	if _, err := NewTypedReviewPreview(ActionDeploymentRollback, fixtures.Rollback.Preview.Target, strings.Repeat("1", 64), PodEvictPreviewChange{}); err == nil {
		t.Error("NewTypedReviewPreview accepted mismatched payload type")
	}
	if _, err := NewTypedReviewExecuteResult(ActionCronJobTrigger, fixtures.Trigger.Execute.Target, CronJobTriggerResult{
		JobNamespace:  "shop",
		JobName:       "nightly-manual-1",
		JobUID:        fixtures.Trigger.Execute.Target.UID, // must differ from CronJob UID
		PayloadDigest: "sha256:" + strings.Repeat("b", 64),
	}); err == nil {
		t.Error("NewTypedReviewExecuteResult accepted trigger jobUID equal to CronJob UID")
	}
}

func TestScalarReviewViewJSONPreserved(t *testing.T) {
	view := ReviewView{
		Action:          VerbScale,
		Kind:            "Deployment",
		Namespace:       "shop",
		Name:            "checkout",
		UID:             "deploy-uid-1",
		ResourceVersion: "412",
		Generation:      7,
		ReviewToken:     strings.Repeat("ab", 32),
		Field:           "spec.replicas",
		Before:          int64(2),
		After:           int64(5),
		Effect:          "The workload controller reconciles the requested replica count.",
	}
	got, err := json.Marshal(view)
	if err != nil {
		t.Fatalf("Marshal scalar ReviewView: %v", err)
	}
	want := `{"action":"scale","kind":"Deployment","namespace":"shop","name":"checkout","uid":"deploy-uid-1","resourceVersion":"412","generation":7,"reviewToken":"` + strings.Repeat("ab", 32) + `","field":"spec.replicas","before":2,"after":5,"effect":"The workload controller reconciles the requested replica count."}`
	if string(got) != want {
		t.Fatalf("scalar ReviewView JSON changed:\ngot:  %s\nwant: %s", got, want)
	}
}
