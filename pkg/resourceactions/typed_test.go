package resourceactions

import (
	"bytes"
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"
)

type actionFixturePair struct {
	Preview ActionPreview       `json:"preview"`
	Execute ActionExecuteResult `json:"execute"`
}

type actionFixtureSet struct {
	Scale    actionFixturePair `json:"scale"`
	Restart  actionFixturePair `json:"restart"`
	Rollback actionFixturePair `json:"rollback"`
	Trigger  actionFixturePair `json:"trigger"`
	Evict    actionFixturePair `json:"evict"`
}

func representativeActionFixtures(t *testing.T) actionFixtureSet {
	t.Helper()

	deployTarget := ObservedTarget{
		Group:           "apps",
		Kind:            "Deployment",
		Namespace:       "shop",
		Name:            "checkout",
		UID:             "deploy-uid-1",
		ResourceVersion: "412",
		Generation:      7,
	}

	scalePreview, err := NewActionPreview(
		ActionDeploymentScale,
		deployTarget,
		ScaleParams{Replicas: 5},
		strings.Repeat("4", 64),
		FieldChange{
			Field:  "spec.replicas",
			Before: int64(2),
			After:  int64(5),
			Effect: "The workload controller reconciles the requested replica count.",
		},
	)
	if err != nil {
		t.Fatalf("NewActionPreview(scale): %v", err)
	}
	scaleExec, err := NewActionExecuteResult(
		ActionDeploymentScale,
		deployTarget,
		OutcomeStored,
		FieldChangeResult{
			Field:           "spec.replicas",
			Before:          int64(2),
			After:           int64(5),
			Effect:          "The workload controller reconciles the requested replica count.",
			ResourceVersion: "415",
			Generation:      8,
		},
	)
	if err != nil {
		t.Fatalf("NewActionExecuteResult(scale): %v", err)
	}

	restartAt := "2026-11-28T12:00:00.123456789Z"
	restartPreview, err := NewActionPreview(
		ActionDeploymentRestart,
		deployTarget,
		RestartExecuteParams{RestartAt: restartAt},
		strings.Repeat("5", 64),
		FieldChange{
			Field:  `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]`,
			Before: nil,
			After:  restartAt,
			Effect: "The workload controller rolls Pods using its configured update strategy.",
		},
	)
	if err != nil {
		t.Fatalf("NewActionPreview(restart): %v", err)
	}
	restartExec, err := NewActionExecuteResult(
		ActionDeploymentRestart,
		deployTarget,
		OutcomeStored,
		FieldChangeResult{
			Field:           `spec.template.metadata.annotations["kubectl.kubernetes.io/restartedAt"]`,
			Before:          nil,
			After:           restartAt,
			Effect:          "The workload controller rolls Pods using its configured update strategy.",
			ResourceVersion: "416",
			Generation:      8,
		},
	)
	if err != nil {
		t.Fatalf("NewActionExecuteResult(restart): %v", err)
	}

	rollbackDigest := "sha256:" + strings.Repeat("a", 64)
	rollbackPreview, err := NewActionPreview(
		ActionDeploymentRollback,
		deployTarget,
		RollbackParams{Revision: 5},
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
		t.Fatalf("NewActionPreview(rollback): %v", err)
	}
	rollbackExec, err := NewActionExecuteResult(
		ActionDeploymentRollback,
		deployTarget,
		OutcomeStored,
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
		t.Fatalf("NewActionExecuteResult(rollback): %v", err)
	}

	triggerTarget := ObservedTarget{
		Group:           "batch",
		Kind:            "CronJob",
		Namespace:       "shop",
		Name:            "nightly-reconcile",
		UID:             "cj-uid-2",
		ResourceVersion: "88",
		Generation:      3,
	}
	triggerDigest := "sha256:" + strings.Repeat("b", 64)
	triggerPreview, err := NewActionPreview(
		ActionCronJobTrigger,
		triggerTarget,
		CronJobTriggerExecuteParams{JobName: "nightly-reconcile-manual-7f9k2"},
		strings.Repeat("2", 64),
		CronJobTriggerPreviewChange{
			JobName:       "nightly-reconcile-manual-7f9k2",
			PayloadDigest: triggerDigest,
		},
	)
	if err != nil {
		t.Fatalf("NewActionPreview(trigger): %v", err)
	}
	triggerExec, err := NewActionExecuteResult(
		ActionCronJobTrigger,
		triggerTarget,
		OutcomeCreated,
		CronJobTriggerResult{
			JobNamespace:  "shop",
			JobName:       "nightly-reconcile-manual-7f9k2",
			JobUID:        "job-uid-99",
			PayloadDigest: triggerDigest,
		},
	)
	if err != nil {
		t.Fatalf("NewActionExecuteResult(trigger): %v", err)
	}

	evictTarget := ObservedTarget{
		Group:           "",
		Kind:            "Pod",
		Namespace:       "shop",
		Name:            "checkout-6f8b9c7d5-x9z2k",
		UID:             "pod-uid-3",
		ResourceVersion: "1205",
	}
	evictPreview, err := NewActionPreview(
		ActionPodEvict,
		evictTarget,
		nil,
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
		t.Fatalf("NewActionPreview(evict): %v", err)
	}
	evictExec, err := NewActionExecuteResult(
		ActionPodEvict,
		evictTarget,
		OutcomeAccepted,
		PodEvictResult{
			Accepted: true,
		},
	)
	if err != nil {
		t.Fatalf("NewActionExecuteResult(evict): %v", err)
	}

	return actionFixtureSet{
		Scale:    actionFixturePair{Preview: scalePreview, Execute: scaleExec},
		Restart:  actionFixturePair{Preview: restartPreview, Execute: restartExec},
		Rollback: actionFixturePair{Preview: rollbackPreview, Execute: rollbackExec},
		Trigger:  actionFixturePair{Preview: triggerPreview, Execute: triggerExec},
		Evict:    actionFixturePair{Preview: evictPreview, Execute: evictExec},
	}
}

func TestActionFixtureAgreement(t *testing.T) {
	want := representativeActionFixtures(t)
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

	var rawSet map[string]struct {
		Preview json.RawMessage `json:"preview"`
		Execute json.RawMessage `json:"execute"`
	}
	if err := json.Unmarshal(gotBytes, &rawSet); err != nil {
		t.Fatalf("Unmarshal raw fixture set: %v", err)
	}

	for name, pair := range rawSet {
		t.Run(name, func(t *testing.T) {
			prevEnv, prevChange, err := DecodeActionPreview(pair.Preview)
			if err != nil {
				t.Fatalf("DecodeActionPreview(%s): %v", name, err)
			}
			execEnv, execRes, err := DecodeActionExecuteResult(pair.Execute)
			if err != nil {
				t.Fatalf("DecodeActionExecuteResult(%s): %v", name, err)
			}
			if prevEnv.ActionID != execEnv.ActionID || prevEnv.Target != execEnv.Target {
				t.Fatalf("preview/execute envelope mismatch: prev=%+v exec=%+v", prevEnv, execEnv)
			}
			switch prevEnv.ActionID {
			case ActionDeploymentScale:
				c := prevChange.(FieldChange)
				r := execRes.(FieldChangeResult)
				if execEnv.Outcome != OutcomeStored || c.Field != r.Field || r.ResourceVersion != "415" || r.Generation != 8 {
					t.Fatalf("scale preview/result mismatch: %+v vs %+v (outcome=%s)", c, r, execEnv.Outcome)
				}
			case ActionDeploymentRestart:
				c := prevChange.(FieldChange)
				r := execRes.(FieldChangeResult)
				if execEnv.Outcome != OutcomeStored || c.After != r.After || r.ResourceVersion != "416" {
					t.Fatalf("restart preview/result mismatch: %+v vs %+v (outcome=%s)", c, r, execEnv.Outcome)
				}
			case ActionDeploymentRollback:
				c := prevChange.(DeploymentRollbackPreviewChange)
				r := execRes.(DeploymentRollbackResult)
				if execEnv.Outcome != OutcomeStored || c.Revision != r.Revision || c.ReplicaSetUID != r.ReplicaSetUID || c.TemplateDigest != r.TemplateDigest {
					t.Fatalf("rollback preview/result mismatch: %+v vs %+v", c, r)
				}
			case ActionCronJobTrigger:
				c := prevChange.(CronJobTriggerPreviewChange)
				r := execRes.(CronJobTriggerResult)
				if execEnv.Outcome != OutcomeCreated || c.JobName != r.JobName || c.PayloadDigest != r.PayloadDigest || r.JobNamespace != execEnv.Target.Namespace {
					t.Fatalf("trigger preview/result mismatch: %+v vs %+v", c, r)
				}
			case ActionPodEvict:
				c := prevChange.(PodEvictPreviewChange)
				if c.Controller.Kind == "" || c.Controller.Name == "" {
					t.Fatalf("evict preview missing required controller: %+v", c)
				}
				r := execRes.(PodEvictResult)
				if execEnv.Outcome != OutcomeAccepted || !r.Accepted {
					t.Fatalf("evict result invalid: %+v (outcome=%s)", r, execEnv.Outcome)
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
	for _, stage := range []ActionStage{StagePreview, StageExecute} {
		got, err := DecodeActionParameters(rollbackSpec, json.RawMessage(`{"revision":3}`), stage, now)
		if err != nil || got != (RollbackParams{Revision: 3}) {
			t.Fatalf("rollback stage=%s valid revision: got %+v, err %v", stage, got, err)
		}
		for _, bad := range []string{``, `null`, `{}`, `{"revision":0}`, `{"revision":-2}`, `{"revision":null}`, `{"revision":"3"}`, `{"revision":3,"extra":1}`, `{"revision":1,"revision":2}`} {
			if _, err := DecodeActionParameters(rollbackSpec, json.RawMessage(bad), stage, now); err == nil {
				t.Errorf("rollback stage=%s accepted %s", stage, bad)
			}
		}
	}
	if _, err := DecodeActionParameters(rollbackSpec, nil, StageAccess, now); err != nil {
		t.Fatalf("rollback access rejected omitted params: %v", err)
	}

	triggerSpec, ok := LookupByID(ActionCronJobTrigger)
	if !ok {
		t.Fatal("missing trigger spec")
	}
	if got, err := DecodeActionParameters(triggerSpec, nil, StagePreview, now); err != nil || got != (NoParams{}) {
		t.Fatalf("trigger preview with no params: got %+v, err %v", got, err)
	}
	for _, bad := range []string{`{}`, `null`, `{"jobName":"nightly-manual-1"}`} {
		if _, err := DecodeActionParameters(triggerSpec, json.RawMessage(bad), StagePreview, now); err == nil {
			t.Errorf("trigger preview accepted %s", bad)
		}
	}
	if got, err := DecodeActionParameters(triggerSpec, json.RawMessage(`{"jobName":"nightly-manual-7f9k2"}`), StageExecute, now); err != nil || got != (CronJobTriggerExecuteParams{JobName: "nightly-manual-7f9k2"}) {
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
		if _, err := DecodeActionParameters(triggerSpec, json.RawMessage(bad), StageExecute, now); err == nil {
			t.Errorf("trigger execute accepted %s", bad)
		}
	}

	evictSpec, ok := LookupByID(ActionPodEvict)
	if !ok {
		t.Fatal("missing evict spec")
	}
	for _, stage := range []ActionStage{StageAccess, StagePreview, StageExecute} {
		if got, err := DecodeActionParameters(evictSpec, nil, stage, now); err != nil || got != (NoParams{}) {
			t.Fatalf("evict stage=%s with no params: got %+v, err %v", stage, got, err)
		}
		for _, bad := range []string{`{}`, `null`, `{"gracePeriodSeconds":10}`} {
			if _, err := DecodeActionParameters(evictSpec, json.RawMessage(bad), stage, now); err == nil {
				t.Errorf("evict stage=%s accepted %s", stage, bad)
			}
		}
	}
}

func TestAdditiveResponseDecodingAndStrictInvariants(t *testing.T) {
	fixtures := representativeActionFixtures(t)
	validRollbackPreview, _ := json.Marshal(fixtures.Rollback.Preview)
	validScalePreview, _ := json.Marshal(fixtures.Scale.Preview)
	validEvictExec, _ := json.Marshal(fixtures.Evict.Execute)
	validTriggerExec, _ := json.Marshal(fixtures.Trigger.Execute)

	// Additive unknown fields on envelope, target, change, and result are accepted.
	if _, _, err := DecodeActionPreview([]byte(strings.Replace(string(validRollbackPreview), `"previewToken"`, `"futureEnvelopeField":1,"previewToken"`, 1))); err != nil {
		t.Errorf("DecodeActionPreview rejected additive envelope field: %v", err)
	}
	if _, _, err := DecodeActionPreview([]byte(strings.Replace(string(validScalePreview), `"field":"spec.replicas"`, `"field":"spec.replicas","routingImpact":{"matchedPods":3}`, 1))); err != nil {
		t.Errorf("DecodeActionPreview rejected additive change field: %v", err)
	}
	if _, _, err := DecodeActionExecuteResult([]byte(strings.Replace(string(validEvictExec), `"accepted":true`, `"accepted":true,"futureDetail":"ok"`, 1))); err != nil {
		t.Errorf("DecodeActionExecuteResult rejected additive result field: %v", err)
	}
	if _, err := DecodeActionAccessResponse([]byte(`{"actionId":"core/Pod/evict","access":"allowed","futureHint":"ok"}`)); err != nil {
		t.Errorf("DecodeActionAccessResponse rejected additive field: %v", err)
	}

	// Duplicate keys are still rejected everywhere.
	if _, _, err := DecodeActionPreview([]byte(strings.Replace(string(validRollbackPreview), `"revision":5`, `"revision":5,"revision":6`, 1))); err == nil {
		t.Error("DecodeActionPreview accepted duplicate key in change")
	}
	if _, _, err := DecodeActionExecuteResult([]byte(strings.Replace(string(validEvictExec), `"outcome":"accepted"`, `"outcome":"stored","outcome":"accepted"`, 1))); err == nil {
		t.Error("DecodeActionExecuteResult accepted duplicate key in envelope")
	}

	// Executable preview.parameters remain strictly validated (unknown field or mismatch rejected).
	if _, _, err := DecodeActionPreview([]byte(strings.Replace(string(validScalePreview), `"replicas":5`, `"replicas":5,"extraParam":true`, 1))); err == nil {
		t.Error("DecodeActionPreview accepted unknown key in executable parameters")
	}
	if _, _, err := DecodeActionPreview([]byte(strings.Replace(string(validScalePreview), `"replicas":5`, `"replicas":4`, 1))); err == nil {
		t.Error("DecodeActionPreview accepted parameters.replicas mismatching change.after")
	}

	// Wrong outcome or invalid result semantics are rejected.
	if _, _, err := DecodeActionExecuteResult([]byte(strings.Replace(string(validEvictExec), `"outcome":"accepted"`, `"outcome":"stored"`, 1))); err == nil {
		t.Error("DecodeActionExecuteResult accepted wrong outcome for evict")
	}
	if _, _, err := DecodeActionExecuteResult([]byte(strings.Replace(string(validEvictExec), `"accepted":true`, `"accepted":false`, 1))); err == nil {
		t.Error("DecodeActionExecuteResult accepted evict accepted=false")
	}
	if _, _, err := DecodeActionExecuteResult([]byte(strings.Replace(string(validTriggerExec), `"outcome":"created"`, `"outcome":"stored"`, 1))); err == nil {
		t.Error("DecodeActionExecuteResult accepted wrong outcome for trigger")
	}

	// Evict preview without required controller, blank nodeName, or nil podDisruptionBudgets rejected.
	if _, err := NewActionPreview(ActionPodEvict, fixtures.Evict.Preview.Target, nil, strings.Repeat("3", 64), PodEvictPreviewChange{}); err == nil {
		t.Error("NewActionPreview accepted evict preview without controller")
	}
	if _, err := NewActionPreview(ActionPodEvict, fixtures.Evict.Preview.Target, nil, strings.Repeat("3", 64), PodEvictPreviewChange{
		Controller: PodControllerRef{Kind: "ReplicaSet", Name: "web"},
		NodeName:   "   ",
	}); err == nil {
		t.Error("NewActionPreview accepted evict preview with whitespace nodeName")
	}
	if _, err := NewActionPreview(ActionPodEvict, fixtures.Evict.Preview.Target, nil, strings.Repeat("3", 64), PodEvictPreviewChange{
		Controller: PodControllerRef{Kind: "ReplicaSet", Name: "web"},
		Disruption: &PodDisruptionContext{},
	}); err == nil {
		t.Error("NewActionPreview accepted evict preview with nil podDisruptionBudgets")
	}
	if _, err := NewActionPreview(ActionPodEvict, fixtures.Evict.Preview.Target, nil, strings.Repeat("3", 64), PodEvictPreviewChange{
		Controller: PodControllerRef{Kind: "ReplicaSet", Name: "web"},
		Disruption: &PodDisruptionContext{PodDisruptionBudgets: []string{}},
	}); err != nil {
		t.Errorf("NewActionPreview rejected checked zero-PDB disruption context: %v", err)
	}

	// Mismatched Go concrete type or trigger jobUID == target.UID rejected.
	if _, err := NewActionPreview(ActionDeploymentRollback, fixtures.Rollback.Preview.Target, RollbackParams{Revision: 5}, strings.Repeat("1", 64), PodEvictPreviewChange{}); err == nil {
		t.Error("NewActionPreview accepted mismatched payload type")
	}
	if _, err := NewActionExecuteResult(ActionCronJobTrigger, fixtures.Trigger.Execute.Target, OutcomeCreated, CronJobTriggerResult{
		JobNamespace:  "shop",
		JobName:       "nightly-manual-1",
		JobUID:        fixtures.Trigger.Execute.Target.UID,
		PayloadDigest: "sha256:" + strings.Repeat("b", 64),
	}); err == nil {
		t.Error("NewActionExecuteResult accepted trigger jobUID equal to CronJob UID")
	}

	// Cluster-scoped ObservedTarget omits namespace cleanly.
	nodeSpec := Spec{
		ID:         "core/Node/cordon",
		Key:        ActionKey{Group: "", Kind: "Node", Action: "cordon"},
		Target:     TargetResource{Group: "", Version: "v1", Kind: "Node", Resource: "nodes", Scope: ScopeCluster},
		Reviewable: true,
	}
	if err := ValidateObservedTarget(nodeSpec, ObservedTarget{Group: "", Kind: "Node", Name: "node-1", UID: "n-1", ResourceVersion: "12"}); err != nil {
		t.Fatalf("ValidateObservedTarget(cluster) failed: %v", err)
	}
	if err := ValidateObservedTarget(nodeSpec, ObservedTarget{Group: "", Kind: "Node", Namespace: "default", Name: "node-1", UID: "n-1", ResourceVersion: "12"}); err == nil {
		t.Error("ValidateObservedTarget(cluster) accepted namespace")
	}
}
