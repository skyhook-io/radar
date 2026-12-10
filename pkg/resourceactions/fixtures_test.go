package resourceactions

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

type contractFixtureFile struct {
	ContractVersion int             `json:"contractVersion"`
	Catalog         json.RawMessage `json:"catalog"`
	Access          struct {
		Request  json.RawMessage `json:"request"`
		Response json.RawMessage `json:"response"`
	} `json:"access"`
	Preview struct {
		Request  json.RawMessage `json:"request"`
		Response json.RawMessage `json:"response"`
	} `json:"preview"`
	Facts   map[string]json.RawMessage `json:"facts"`
	Execute struct {
		Request          json.RawMessage `json:"request"`
		AppliedResponse  json.RawMessage `json:"appliedResponse"`
		ReplayedResponse json.RawMessage `json:"replayedResponse"`
		NoopResponse     json.RawMessage `json:"noopResponse"`
		AcceptedResponse json.RawMessage `json:"acceptedResponse"`
	} `json:"execute"`
	Observe struct {
		Request                 json.RawMessage `json:"request"`
		LandedResponse          json.RawMessage `json:"landedResponse"`
		UnknownResponse         json.RawMessage `json:"unknownResponse"`
		TerminalUnknownResponse json.RawMessage `json:"terminalUnknownResponse"`
	} `json:"observe"`
	Errors []struct {
		HTTPStatus int           `json:"httpStatus"`
		Body       ErrorResponse `json:"body"`
	} `json:"errors"`
	ParameterValidation struct {
		Valid []struct {
			Name     string   `json:"name"`
			ActionID ActionID `json:"actionId"`
			Raw      string   `json:"raw"`
			Expected int64    `json:"expected"`
		} `json:"valid"`
		Invalid []struct {
			Name     string   `json:"name"`
			ActionID ActionID `json:"actionId"`
			Raw      string   `json:"raw"`
		} `json:"invalid"`
	} `json:"parameterValidation"`
}

func assertRoundTripExact[T any](t *testing.T, label string, raw json.RawMessage) T {
	t.Helper()
	var dst T
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&dst); err != nil {
		t.Fatalf("%s decode into %T failed: %v", label, dst, err)
	}
	reencoded, err := json.Marshal(dst)
	if err != nil {
		t.Fatalf("%s re-marshal failed: %v", label, err)
	}
	var wantCompact bytes.Buffer
	if err := json.Compact(&wantCompact, raw); err != nil {
		t.Fatalf("%s compact failed: %v", label, err)
	}
	var gotObj, wantObj any
	if err := json.Unmarshal(reencoded, &gotObj); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(wantCompact.Bytes(), &wantObj); err != nil {
		t.Fatal(err)
	}
	gotNorm, _ := json.Marshal(gotObj)
	wantNorm, _ := json.Marshal(wantObj)
	if string(gotNorm) != string(wantNorm) {
		t.Fatalf("%s wire drift:\n got: %s\nwant: %s", label, gotNorm, wantNorm)
	}
	return dst
}

func TestContractFixturesValidateAgainstWireTypes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "contract_fixtures.json"))
	if err != nil {
		t.Fatalf("read contract_fixtures.json: %v", err)
	}
	var fx contractFixtureFile
	if err := json.Unmarshal(raw, &fx); err != nil {
		t.Fatalf("unmarshal contract_fixtures.json: %v", err)
	}
	catalog := assertRoundTripExact[CatalogResponse](t, "catalog", fx.Catalog)
	if fx.ContractVersion != ContractVersion || len(catalog.Actions) != 51 {
		t.Fatalf("contractVersion=%d actions=%d, want 1/51", fx.ContractVersion, len(catalog.Actions))
	}

	assertRoundTripExact[AccessRequest](t, "access.request", fx.Access.Request)
	assertRoundTripExact[AccessResponse](t, "access.response", fx.Access.Response)
	assertRoundTripExact[PreviewRequest](t, "preview.request", fx.Preview.Request)
	prevResp := assertRoundTripExact[PreviewResponse](t, "preview.response", fx.Preview.Response)
	if len(prevResp.FromPreview.Preconditions) != 1 {
		t.Fatalf("preview response preconditions = %d, want 1", len(prevResp.FromPreview.Preconditions))
	}

	decodedFacts := make(map[string]Fact, 4)
	for _, name := range []string{"knownPresent", "knownGitOps", "knownAbsent", "incomplete"} {
		rawFact, ok := fx.Facts[name]
		if !ok {
			t.Fatalf("contract_fixtures.json missing facts.%s", name)
		}
		decodedFacts[name] = assertRoundTripExact[Fact](t, "facts."+name, rawFact)
	}

	autoFact := decodedFacts["knownPresent"]
	if autoFact.State != FactStateKnown || autoFact.Reason != "" {
		t.Fatalf("facts.knownPresent = (state=%q reason=%q), want known/empty", autoFact.State, autoFact.Reason)
	}
	autoVal, err := autoFact.Autoscaler()
	if err != nil {
		t.Fatalf("facts.knownPresent.Autoscaler(): %v", err)
	}
	wantAuto := &AutoscalerFactValue{
		Controllers: []FactControllerRef{{
			Group:     "autoscaling",
			Kind:      "HorizontalPodAutoscaler",
			Namespace: "shop",
			Name:      "checkout-hpa",
		}},
	}
	if !reflect.DeepEqual(autoVal, wantAuto) {
		t.Fatalf("facts.knownPresent.Autoscaler() = %#v, want %#v", autoVal, wantAuto)
	}

	gitopsFact := decodedFacts["knownGitOps"]
	if gitopsFact.State != FactStateKnown || gitopsFact.Reason != "" {
		t.Fatalf("facts.knownGitOps = (state=%q reason=%q), want known/empty", gitopsFact.State, gitopsFact.Reason)
	}
	gitopsVal, err := gitopsFact.GitOps()
	if err != nil {
		t.Fatalf("facts.knownGitOps.GitOps(): %v", err)
	}
	yes, no := true, false
	wantGitOps := &GitOpsFactValue{
		Controllers: []GitOpsFactController{{
			Group:     "argoproj.io",
			Kind:      "Application",
			Namespace: "argocd",
			Name:      "shop-app",
			Auto:      &yes,
			SelfHeal:  &yes,
			Prune:     &no,
		}},
		Via: &FactControllerRef{
			Group:     "apps",
			Kind:      "Deployment",
			Namespace: "shop",
			Name:      "checkout",
		},
	}
	if !reflect.DeepEqual(gitopsVal, wantGitOps) {
		t.Fatalf("facts.knownGitOps.GitOps() = %#v, want %#v", gitopsVal, wantGitOps)
	}

	absentFact := decodedFacts["knownAbsent"]
	if absentFact.State != FactStateKnown || absentFact.Reason != "" || string(bytes.TrimSpace(absentFact.Value)) != "null" {
		t.Fatalf("facts.knownAbsent = (state=%q value=%s reason=%q), want known/null/empty", absentFact.State, absentFact.Value, absentFact.Reason)
	}
	if got, err := absentFact.Autoscaler(); err != nil || got != nil {
		t.Fatalf("facts.knownAbsent.Autoscaler() = (%#v, %v), want (nil, nil)", got, err)
	}
	if got, err := absentFact.GitOps(); err != nil || got != nil {
		t.Fatalf("facts.knownAbsent.GitOps() = (%#v, %v), want (nil, nil)", got, err)
	}

	incFact := decodedFacts["incomplete"]
	if incFact.State != FactStateIncomplete || incFact.Reason != "user_forbidden" || len(bytes.TrimSpace(incFact.Value)) != 0 {
		t.Fatalf("facts.incomplete = (state=%q value=%s reason=%q), want incomplete/omitted/user_forbidden", incFact.State, incFact.Value, incFact.Reason)
	}
	if got, err := incFact.Autoscaler(); err != nil || got != nil {
		t.Fatalf("facts.incomplete.Autoscaler() = (%#v, %v), want (nil, nil)", got, err)
	}
	if got, err := incFact.GitOps(); err != nil || got != nil {
		t.Fatalf("facts.incomplete.GitOps() = (%#v, %v), want (nil, nil)", got, err)
	}

	assertRoundTripExact[ExecuteRequest](t, "execute.request", fx.Execute.Request)
	assertRoundTripExact[ExecuteResponse](t, "execute.appliedResponse", fx.Execute.AppliedResponse)
	assertRoundTripExact[ExecuteResponse](t, "execute.replayedResponse", fx.Execute.ReplayedResponse)
	assertRoundTripExact[ExecuteResponse](t, "execute.noopResponse", fx.Execute.NoopResponse)
	accepted := assertRoundTripExact[ExecuteResponse](t, "execute.acceptedResponse", fx.Execute.AcceptedResponse)
	if accepted.Outcome != OutcomeAccepted || accepted.ExecutedAs == nil || accepted.ExecutedAs.User == "" || accepted.Effects != nil {
		t.Fatalf("execute.acceptedResponse = %+v, want attributed accepted without effects", accepted)
	}

	assertRoundTripExact[ObserveRequest](t, "observe.request", fx.Observe.Request)
	landedObs := assertRoundTripExact[ObserveResponse](t, "observe.landedResponse", fx.Observe.LandedResponse)
	if landedObs.Dispatch.State != ObserveStateLanded || !landedObs.Dispatch.Terminal {
		t.Fatalf("observe.landedResponse = %+v", landedObs)
	}
	unknownObs := assertRoundTripExact[ObserveResponse](t, "observe.unknownResponse", fx.Observe.UnknownResponse)
	if unknownObs.Dispatch.State != ObserveStateUnknown || unknownObs.Dispatch.Terminal {
		t.Fatalf("observe.unknownResponse = %+v", unknownObs)
	}
	termUnknownObs := assertRoundTripExact[ObserveResponse](t, "observe.terminalUnknownResponse", fx.Observe.TerminalUnknownResponse)
	if termUnknownObs.Dispatch.State != ObserveStateUnknown || !termUnknownObs.Dispatch.Terminal {
		t.Fatalf("observe.terminalUnknownResponse = %+v", termUnknownObs)
	}

	seenCodes := map[ErrorCode]bool{}
	for _, e := range fx.Errors {
		seenCodes[e.Body.Code] = true
		if e.Body.Dispatch != DispatchNotDispatched && e.Body.Retry == RetryLater {
			t.Errorf("error fixture %q illegally pairs dispatch=%q with retry=later", e.Body.Code, e.Body.Dispatch)
		}
		if e.Body.Code == ErrCodeConnectionChanged && (e.HTTPStatus != 409 || e.Body.Retry != RetryNone || e.Body.Dispatch != DispatchNotDispatched) {
			t.Errorf("connection_changed fixture = %+v, want 409/none/not_dispatched", e)
		}
		if e.Body.Code == ErrCodeTargetReplaced && (e.HTTPStatus != 409 || e.Body.Retry != RetryNone || e.Body.Dispatch != DispatchNotDispatched) {
			t.Errorf("target_replaced fixture = %+v, want 409/none/not_dispatched", e)
		}
		if e.Body.Code == ErrCodePartiallyApplied {
			p := e.Body.Partial
			if e.HTTPStatus != 503 || e.Body.Retry != RetryReapprove || e.Body.Dispatch != DispatchPartial || p == nil || len(p.Remaining) == 0 || p.RemainingTotal < len(p.Remaining) {
				t.Errorf("partially_applied fixture must be 503/reapprove/partial with a remaining list, got %d %+v", e.HTTPStatus, e.Body)
			}
		} else if e.Body.Partial != nil {
			t.Errorf("error fixture %q must not carry a partial block", e.Body.Code)
		}
	}
	var rawErrors struct {
		Errors []struct {
			Body json.RawMessage `json:"body"`
		} `json:"errors"`
	}
	if err := json.Unmarshal(raw, &rawErrors); err != nil {
		t.Fatal(err)
	}
	for i, e := range rawErrors.Errors {
		assertRoundTripExact[ErrorResponse](t, "errors."+string(fx.Errors[i].Body.Code), e.Body)
	}
	allCodes := []ErrorCode{
		ErrCodeInvalidRequest, ErrCodeConnectionChanged, ErrCodePreviewRequired, ErrCodeIdentityRequired,
		ErrCodeForbidden, ErrCodeActionNotFound, ErrCodeTargetNotFound,
		ErrCodePreviewMismatch, ErrCodeTargetReplaced, ErrCodeActionVersionMismatch,
		ErrCodeAPIVersionUnavailable, ErrCodeExecutionConflict,
		ErrCodeActionNotApplicable, ErrCodeTemporarilyUnavailable, ErrCodeDispatchUnknown,
		ErrCodePartiallyApplied,
	}
	for _, c := range allCodes {
		if !seenCodes[c] {
			t.Errorf("contract_fixtures.json missing error code %q", c)
		}
	}
	if len(seenCodes) != len(allCodes) {
		t.Errorf("contract_fixtures.json has unexpected error codes: got %d unique, want %d", len(seenCodes), len(allCodes))
	}

	if len(fx.ParameterValidation.Valid) == 0 || len(fx.ParameterValidation.Invalid) == 0 {
		t.Fatal("contract_fixtures.json missing parameterValidation fixtures")
	}
	for _, tc := range fx.ParameterValidation.Valid {
		got, err := DecodeParameters(tc.ActionID, json.RawMessage(tc.Raw))
		if err != nil {
			t.Errorf("parameterValidation.valid.%s (%s %s) failed: %v", tc.Name, tc.ActionID, tc.Raw, err)
			continue
		}
		switch v := got.(type) {
		case ScaleParams:
			if int64(v.Replicas) != tc.Expected {
				t.Errorf("parameterValidation.valid.%s = %d, want %d", tc.Name, v.Replicas, tc.Expected)
			}
		case RollbackParams:
			if v.Revision != tc.Expected {
				t.Errorf("parameterValidation.valid.%s = %d, want %d", tc.Name, v.Revision, tc.Expected)
			}
		default:
			t.Errorf("parameterValidation.valid.%s unexpected type %T", tc.Name, got)
		}
	}
	for _, tc := range fx.ParameterValidation.Invalid {
		if err := ValidateParameters(tc.ActionID, json.RawMessage(tc.Raw)); err == nil {
			t.Errorf("parameterValidation.invalid.%s (%s %s) unexpectedly succeeded", tc.Name, tc.ActionID, tc.Raw)
		}
	}
}
