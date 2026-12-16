package ai

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/investigationrefs"
	"github.com/skyhook-io/radar/pkg/investigation"
	"github.com/skyhook-io/radar/pkg/issuesapi"
)

const scaleReceipt = `{"status":"ok","action":"scale","group":"apps","kind":"Deployment","namespace":"prod","name":"api","uid":"written","replicas":2,"scaledAt":"2026-12-01T12:00:00Z"}`

func TestScaleAutomaticVerification(t *testing.T) {
	for _, tc := range []struct {
		name     string
		uid      string
		issueRef string
		healthy  bool
	}{
		{"complete", "written", "current", true},
		{"replacement", "replacement", "current", false},
		{"controller only", "written", "", false},
		{"failed repeat without a reference", "written", "failed", false},
		{"truncated retry with issued ref", "written", "truncated", false},
		{"altered error with issued ref", "written", "altered", false},
		{"different server namespace on workload read", "written", "different", false},
		{"linked issue cleared", "written", "cleared", true},
		{"linked issue active", "written", "active", false},
		{"linked issue unavailable", "written", "unknown", false},
		{"missing detector", "written", "missing", false},
		{"unissued symptom", "written", "unissued", false},
		{"old symptom", "written", "earlier", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, r, calls := controlledRunManager(t, newBarrierRunStore(""))
			switch tc.issueRef {
			case "active", "cleared", "unknown", "missing":
				r.IssueID = "original"
				if tc.issueRef != "missing" {
					m.OriginalIssue = func(_ context.Context, run *Run, _ string) issuesapi.OriginalIssueObservation {
						if run != r || run.Summary().IssueID != "original" {
							t.Error("lost original investigation")
						}
						return issuesapi.OriginalIssueObservation{Status: tc.issueRef}
					}
				}
			}
			oldRef := investigation.NewRef(investigation.NewScope())
			if tc.issueRef == "earlier" {
				r.events = append(r.events, evidenceStep(oldRef, func(s *StepInfo) {
					s.Tool = "issues"
					s.Summary = `{"namespace":"prod"}`
					s.Result = `{"issues":[],"total":0,"total_matched":0}`
				}))
			}
			if err := m.AddTurn(r.ID, "", true, "scale to 2", false, nil); err != nil {
				t.Fatal(err)
			}
			apply := receiveDiagnoseCall(t, calls)
			apply.emit(StreamEvent{Type: "step", Step: &StepInfo{ID: "scale", Tool: "manage_workload", Status: "running", Summary: `{"action":"scale","kind":"deployment","name":"api","namespace":"prod","replicas":2}`}})
			apply.emit(StreamEvent{Type: "step", Step: &StepInfo{ID: "scale", Status: "done", IsError: boolPointer(false), Result: scaleReceipt}})
			apply.respond <- controlledDiagnoseResponse{}
			verify := receiveDiagnoseCall(t, calls)
			if prompt := turnPrompt(verify.request); !verify.request.Verify || !strings.Contains(prompt, `uid="written"`) || !strings.Contains(prompt, "2 replicas") {
				t.Fatalf("missing scale context: %s", prompt)
			}
			scope := verify.request.EvidenceScope
			issued := make(investigationrefs.Records)
			issuedCalls := make(map[string]investigationrefs.Call)
			// A CLI can report arguments on start and omit the tool on completion.
			emit := func(tool, args, result string) string {
				ref := investigation.NewRef(scope)
				issued[ref] = result
				call := investigationrefs.Call{Name: tool, Arguments: args}
				if tool == "get_resource" && tc.issueRef == "different" {
					call.Arguments = strings.Replace(args, "prod", "other", 1)
				}
				issuedCalls[ref] = call
				verify.emit(StreamEvent{Type: "step", Step: &StepInfo{ID: tool, Tool: tool, Status: "running", Summary: args}})
				verify.emit(StreamEvent{Type: "step", Step: &StepInfo{ID: tool, Status: "done", IsError: boolPointer(false), Result: result, EvidenceRef: ref, RadarEvidence: true}})
				return ref
			}
			wait := emit("wait_for", `{"kind":"Deployment","name":"api","namespace":"prod","uid":"written","condition":"rollout"}`,
				`{"kind":"Deployment","apiVersion":"apps/v1","name":"api","namespace":"prod","state":"met","condition":"rollout","objects":[{"name":"api","uid":"written","met":true,"generation":3,"observedGeneration":3,"replicas":{"desired":2,"ready":2}}]}`)
			read := emit("get_resource", `{"kind":"Deployment","namespace":"prod","name":"api","include":"identity"}`,
				fmt.Sprintf(`{"identity":{"uid":%q,"generation":3},"resource":{"kind":"Deployment","apiVersion":"apps/v1","metadata":{"name":"api","namespace":"prod"},"spec":{"replicas":2},"status":{"readyReplicas":2,"replicas":2}}}`, tc.uid))
			items := fmt.Sprintf(`{"role":"context","ref":%q,"claim":"rollout"},{"role":"context","ref":%q,"claim":"replicas"}`, wait, read)
			if tc.issueRef != "" {
				ref := oldRef
				if tc.issueRef != "earlier" {
					ref = emit("issues", `{"namespace":"prod"}`, `{"issues":[],"total":0,"total_matched":0}`)
				}
				if tc.issueRef == "unissued" {
					delete(issued, ref)
				}
				items += fmt.Sprintf(`,{"role":"symptom","ref":%q,"claim":"no pending pods"}`, ref)
			}
			if tc.issueRef == "truncated" || tc.issueRef == "altered" {
				ref := investigation.NewRef(scope)
				issued[ref] = "full response"
				retry := issuedCalls[read]
				retry.IsError = tc.issueRef == "altered"
				issuedCalls[ref] = retry
				verify.emit(StreamEvent{Type: "step", Step: &StepInfo{ID: "retry", Tool: retry.Name, Status: "done", IsError: &retry.IsError,
					EvidenceRef: ref, Result: "partial", Truncated: !retry.IsError, RadarEvidence: !retry.IsError}})
			}
			if tc.issueRef == "failed" {
				verify.emit(StreamEvent{Type: "step", Step: &StepInfo{ID: "retry", Tool: "get_resource", Status: "running", Summary: `{"kind":"Deployment","namespace":"prod","name":"api","include":"identity"}`}})
				verify.emit(StreamEvent{Type: "step", Step: &StepInfo{ID: "retry", Status: "done", IsError: boolPointer(true)}})
			}
			diag := diagnosisFromText("```json\n" + `{"healthy":true,"summary":"Looks healthy","evidence":[` + items + `]}` + "\n```")
			diag.evidenceScope, diag.issuedEvidence, diag.issuedCalls = scope, issued, issuedCalls
			verify.respond <- controlledDiagnoseResponse{diag: diag}
			waitForRunNotInFlight(t, r)
			r.mu.Lock()
			defer r.mu.Unlock()
			got := r.events[len(r.events)-1].Event.Diag
			if got == nil || got.Healthy != tc.healthy || got.Inconclusive == tc.healthy || got.scale != nil || got.issuedCalls != nil {
				t.Fatalf("unexpected terminal verdict: %+v", got)
			}
			if !tc.healthy && strings.Contains(got.Summary, "Looks healthy") {
				t.Fatal("kept unsupported summary")
			}
			t.Log(got.Summary)
		})
	}
}

func TestScaleVerificationScope(t *testing.T) {
	for _, tc := range []struct {
		name, action, result string
		multi, fullLocal     bool
		want                 string
	}{
		{"no input summary", "", scaleReceipt, false, false, "2 replicas"},
		{"scale to zero", "scale", strings.Replace(scaleReceipt, `"replicas":2`, `"replicas":0`, 1), false, false, "0 replicas"},
		{"missing UID", "scale", strings.Replace(scaleReceipt, `"uid":"written"`, `"uid":""`, 1), false, false, "could not be identified"},
		{"other action", "restart", `{"status":"ok"}`, false, false, ""},
		{"multiple writes", "scale", scaleReceipt, true, false, ""},
		{"untrusted tool origin", "scale", scaleReceipt, false, true, ""},
		{"uncertain result", "scale", `{"status":"partial"}`, false, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, r, calls := controlledRunManager(t, newBarrierRunStore(""))
			if tc.fullLocal {
				r.Profile = ExecutionProfileFullLocal
			}
			if err := m.AddTurn(r.ID, "", true, "scale", false, nil); err != nil {
				t.Fatal(err)
			}
			apply := receiveDiagnoseCall(t, calls)
			summary := ""
			if tc.action != "" {
				summary = fmt.Sprintf(`{"action":%q}`, tc.action)
			}
			apply.emit(StreamEvent{Type: "step", Step: &StepInfo{ID: "a", Tool: "manage_workload", Status: "done", Summary: summary, IsError: boolPointer(false), Result: tc.result}})
			if tc.multi {
				emitControlledWriteResult(apply, "b", boolPointer(false))
			}
			apply.respond <- controlledDiagnoseResponse{}
			verify := receiveDiagnoseCall(t, calls)
			if (verify.request.scale == nil) != (tc.want == "") || !strings.Contains(turnPrompt(verify.request), tc.want) {
				t.Errorf("unexpected verification context: %+v", verify.request.scale)
			}
			verify.respond <- controlledDiagnoseResponse{}
			waitForRunNotInFlight(t, r)
		})
	}
}
