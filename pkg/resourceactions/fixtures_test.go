package resourceactions

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

type contractFixtureFile struct {
	ContractVersion int             `json:"contractVersion"`
	Catalog         CatalogResponse `json:"catalog"`
	Access          struct {
		Request  json.RawMessage `json:"request"`
		Response AccessResponse  `json:"response"`
	} `json:"access"`
	Preview struct {
		Request  json.RawMessage `json:"request"`
		Response PreviewResponse `json:"response"`
	} `json:"preview"`
	Execute struct {
		Request          json.RawMessage `json:"request"`
		AppliedResponse  ExecuteResponse `json:"appliedResponse"`
		NoopResponse     ExecuteResponse `json:"noopResponse"`
		AcceptedResponse ExecuteResponse `json:"acceptedResponse"`
	} `json:"execute"`
	Observe struct {
		Request         json.RawMessage `json:"request"`
		LandedResponse  ObserveResponse `json:"landedResponse"`
		UnknownResponse ObserveResponse `json:"unknownResponse"`
	} `json:"observe"`
	Errors []struct {
		HTTPStatus int           `json:"httpStatus"`
		Body       ErrorResponse `json:"body"`
	} `json:"errors"`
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
	if fx.ContractVersion != ContractVersion || len(fx.Catalog.Actions) != 14 {
		t.Fatalf("contractVersion=%d actions=%d, want 1/14", fx.ContractVersion, len(fx.Catalog.Actions))
	}

	var accessReq AccessRequest
	if err := UnmarshalStrictObject(fx.Access.Request, &accessReq); err != nil {
		t.Fatalf("access request fixture invalid: %v", err)
	}
	var previewReq PreviewRequest
	if err := UnmarshalStrictObject(fx.Preview.Request, &previewReq); err != nil {
		t.Fatalf("preview request fixture invalid: %v", err)
	}
	if _, err := DecodeScaleParams(previewReq.Parameters); err != nil {
		t.Fatalf("preview scale params invalid: %v", err)
	}
	if err := ValidateFromPreview(&fx.Preview.Response.FromPreview); err != nil {
		t.Fatalf("preview response fromPreview invalid: %v", err)
	}

	var executeReq ExecuteRequest
	if err := UnmarshalStrictObject(fx.Execute.Request, &executeReq); err != nil {
		t.Fatalf("execute request fixture invalid: %v", err)
	}
	if err := ValidateExecutionID(executeReq.ExecutionID); err != nil {
		t.Fatalf("execute request executionId invalid: %v", err)
	}
	if err := ValidateFromPreview(executeReq.FromPreview); err != nil {
		t.Fatalf("execute request fromPreview invalid: %v", err)
	}

	// Pin that the preview fixture's digest matches the deployment_scale golden vector.
	wantDigest, err := ComputeDigest(DigestInput{
		Version:       1,
		ActionID:      "apps/Deployment/scale",
		ActionVersion: 1,
		Target: DigestTarget{
			Group: "apps", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid-deploy-1", APIVersion: "apps/v1",
		},
		Parameters: map[string]any{"replicas": int64(5)},
		Changes: []DigestChange{{
			Object:     DigestObject{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: "checkout", UID: "uid-deploy-1"},
			ChangeType: ChangeTypeUpdate,
			Deltas:     []DigestDelta{{Path: "/spec/replicas", Before: int64(2), After: int64(5)}},
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	if fx.Preview.Response.FromPreview.Digest != wantDigest {
		t.Fatalf("preview fixture digest = %q, want %q", fx.Preview.Response.FromPreview.Digest, wantDigest)
	}

	var observeReq ObserveRequest
	if err := UnmarshalStrictObject(fx.Observe.Request, &observeReq); err != nil {
		t.Fatalf("observe request fixture invalid: %v", err)
	}
	if err := ValidateFromPreview(observeReq.FromPreview); err != nil {
		t.Fatalf("observe request fromPreview invalid: %v", err)
	}

	// Verify all 15 D4 error codes are represented and honor the no-retry-after-dispatch invariant.
	seenCodes := map[ErrorCode]bool{}
	for _, e := range fx.Errors {
		seenCodes[e.Body.Code] = true
		if e.Body.Dispatch != DispatchNotDispatched && e.Body.Retry == RetryLater {
			t.Errorf("error fixture %q illegally pairs dispatch=%q with retry=later", e.Body.Code, e.Body.Dispatch)
		}
	}
	allCodes := []ErrorCode{
		ErrCodeInvalidRequest, ErrCodePreviewRequired, ErrCodeIdentityRequired,
		ErrCodeForbidden, ErrCodeActionNotFound, ErrCodeTargetNotFound,
		ErrCodePreviewMismatch, ErrCodeTargetReplaced, ErrCodeActionVersionMismatch,
		ErrCodeAPIVersionUnavailable, ErrCodePreviewStale, ErrCodeExecutionConflict,
		ErrCodeActionNotApplicable, ErrCodeTemporarilyUnavailable, ErrCodeDispatchUnknown,
	}
	for _, c := range allCodes {
		if !seenCodes[c] {
			t.Errorf("contract_fixtures.json missing error code %q", c)
		}
	}
}
