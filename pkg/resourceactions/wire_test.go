package resourceactions

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestActionKeyFromPathAndParseActionID(t *testing.T) {
	key, ok := ActionKeyFromPath("core", "Pod", "evict")
	if !ok || key != (ActionKey{Group: "", Kind: "Pod", Verb: "evict"}) {
		t.Fatalf("ActionKeyFromPath core = (%+v, %v)", key, ok)
	}
	if key.ID() != "core/Pod/evict" {
		t.Fatalf("ID() = %q", key.ID())
	}

	parsed, ok := ParseActionID("apps/Deployment/scale")
	if !ok || parsed != (ActionKey{Group: "apps", Kind: "Deployment", Verb: "scale"}) {
		t.Fatalf("ParseActionID = (%+v, %v)", parsed, ok)
	}

	for _, bad := range []ActionID{"", "apps/Deployment", "apps/Deployment/scale/extra", "/Pod/evict", "core//evict", "core/Pod/"} {
		if _, ok := ParseActionID(bad); ok {
			t.Errorf("ParseActionID(%q) unexpectedly succeeded", bad)
		}
	}
}

func TestFactDiscriminatorJSON(t *testing.T) {
	cases := []struct {
		name string
		fact Fact
		want string
	}{
		{
			name: "known_null_absence",
			fact: Fact{State: FactStateKnown, Value: nil},
			want: `{"state":"known","value":null}`,
		},
		{
			name: "known_present_value",
			fact: Fact{
				State: FactStateKnown,
				Value: json.RawMessage(`{"controllers":[{"group":"autoscaling","kind":"HorizontalPodAutoscaler","namespace":"shop","name":"checkout-hpa"}]}`),
			},
			want: `{"state":"known","value":{"controllers":[{"group":"autoscaling","kind":"HorizontalPodAutoscaler","namespace":"shop","name":"checkout-hpa"}]}}`,
		},
		{
			name: "incomplete_omits_value",
			fact: Fact{State: FactStateIncomplete, Value: json.RawMessage(`"ignored"`), Reason: "user_forbidden"},
			want: `{"state":"incomplete","reason":"user_forbidden"}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.fact)
			if err != nil {
				t.Fatal(err)
			}
			if string(raw) != tc.want {
				t.Fatalf("Marshal(Fact) = %s, want %s", raw, tc.want)
			}
			var decoded Fact
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatal(err)
			}
			roundTrip, err := json.Marshal(decoded)
			if err != nil {
				t.Fatal(err)
			}
			var gotObj, wantObj any
			if err := json.Unmarshal(roundTrip, &gotObj); err != nil {
				t.Fatal(err)
			}
			if err := json.Unmarshal([]byte(tc.want), &wantObj); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(gotObj, wantObj) {
				t.Fatalf("round-trip Marshal(Fact) = %s, want %s", roundTrip, tc.want)
			}
		})
	}
}

func TestExecuteResponseEnvelopesJSON(t *testing.T) {
	alice := &CallerIdentity{User: "alice@example.com", Groups: []string{"devs"}}

	noopRaw, err := json.Marshal(ExecuteResponse{
		ExecutionID: "exec-noop",
		Outcome:     OutcomeNoop,
		ExecutedAs:  alice,
		Effects:     []Effect{},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantNoop := `{"executionId":"exec-noop","outcome":"noop","executedAs":{"user":"alice@example.com","groups":["devs"]},"effects":[]}`
	if string(noopRaw) != wantNoop {
		t.Fatalf("noop JSON = %s, want %s", noopRaw, wantNoop)
	}

	replayedRaw, err := json.Marshal(ExecuteResponse{
		ExecutionID: "exec-replay",
		Outcome:     OutcomeApplied,
		Effects:     []Effect{{Object: ObjectRef{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "shop", Name: "web", UID: "u1"}, ResourceVersion: "12"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantReplay := `{"executionId":"exec-replay","outcome":"applied","effects":[{"object":{"apiVersion":"apps/v1","kind":"Deployment","namespace":"shop","name":"web","uid":"u1"},"resourceVersion":"12"}]}`
	if string(replayedRaw) != wantReplay {
		t.Fatalf("replayed JSON = %s, want %s", replayedRaw, wantReplay)
	}

	acceptedRaw, err := json.Marshal(ExecuteResponse{
		ExecutionID: "exec-evict",
		Outcome:     OutcomeAccepted,
		ExecutedAs:  alice,
		Effects:     []Effect{{Object: ObjectRef{APIVersion: "v1", Kind: "Pod"}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	wantAccepted := `{"executionId":"exec-evict","outcome":"accepted","executedAs":{"user":"alice@example.com","groups":["devs"]}}`
	if string(acceptedRaw) != wantAccepted {
		t.Fatalf("accepted JSON = %s, want %s", acceptedRaw, wantAccepted)
	}

	unattributedAcceptedRaw, err := json.Marshal(ExecuteResponse{
		ExecutionID: "exec-evict-unattributed",
		Outcome:     OutcomeAccepted,
	})
	if err != nil {
		t.Fatal(err)
	}
	wantUnattributedAccepted := `{"executionId":"exec-evict-unattributed","outcome":"accepted"}`
	if string(unattributedAcceptedRaw) != wantUnattributedAccepted {
		t.Fatalf("unattributed accepted JSON = %s, want %s", unattributedAcceptedRaw, wantUnattributedAccepted)
	}
}

func TestFromPreviewPreservesOpaquePreconditionsVerbatim(t *testing.T) {
	raw := `{"digest":"v1:sha256:0000000000000000000000000000000000000000000000000000000000000000","actionVersion":1,"apiVersion":"apps/v1","preconditions":[{"strategy":"future_guard","uid":"u1","opaque":{"k":1}}]}`
	var fp FromPreview
	if err := json.Unmarshal([]byte(raw), &fp); err != nil {
		t.Fatal(err)
	}
	out, err := json.Marshal(fp)
	if err != nil {
		t.Fatal(err)
	}
	if string(out) != raw {
		t.Fatalf("FromPreview round-trip = %s, want %s", out, raw)
	}
}

func TestErrorResponsePartialJSON(t *testing.T) {
	plain, err := json.Marshal(ErrorResponse{Code: ErrCodeDispatchUnknown, Message: "m", Retry: RetryNone, Dispatch: DispatchUnknown})
	if err != nil {
		t.Fatal(err)
	}
	if got := string(plain); got != `{"code":"dispatch_unknown","message":"m","retry":"none","dispatch":"unknown"}` {
		t.Fatalf("an envelope without a partial block changed: %s", got)
	}

	partial := ErrorResponse{
		Code:        ErrCodePartiallyApplied,
		Message:     "drain of Node worker-1 is incomplete",
		Retry:       RetryReapprove,
		ExecutionID: "exec-1",
		Dispatch:    DispatchPartial,
		Partial: &PartialOutcome{
			Remaining: []RemainingObject{
				{Object: ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "shop", Name: "bare", UID: "u1"}, State: RemainingLeftInPlace, Reason: "not managed by a controller"},
				{Object: ObjectRef{APIVersion: "v1", Kind: "Pod", Namespace: "shop", Name: "web-2", UID: "u2"}, State: RemainingPDBBlocked},
			},
			RemainingTotal: 2,
		},
	}
	encoded, err := json.Marshal(partial)
	if err != nil {
		t.Fatal(err)
	}
	const want = `{"code":"partially_applied","message":"drain of Node worker-1 is incomplete","retry":"reapprove","executionId":"exec-1","dispatch":"partial",` +
		`"partial":{"remaining":[{"object":{"apiVersion":"v1","kind":"Pod","namespace":"shop","name":"bare","uid":"u1"},"state":"left_in_place","reason":"not managed by a controller"},` +
		`{"object":{"apiVersion":"v1","kind":"Pod","namespace":"shop","name":"web-2","uid":"u2"},"state":"pdb_blocked"}],"remainingTotal":2}}`
	if string(encoded) != want {
		t.Fatalf("got  %s\nwant %s", encoded, want)
	}
	var decoded ErrorResponse
	if err := json.Unmarshal(encoded, &decoded); err != nil || !reflect.DeepEqual(decoded, partial) {
		t.Fatalf("round trip = %+v, %v", decoded, err)
	}

	// A client built before the partial block existed decodes the same envelope,
	// and its dispatch-first rule reads the unfamiliar dispatch as unknown.
	var older struct {
		Code        ErrorCode     `json:"code"`
		Message     string        `json:"message"`
		Retry       RetryPolicy   `json:"retry"`
		ExecutionID string        `json:"executionId,omitempty"`
		Dispatch    DispatchState `json:"dispatch"`
	}
	if err := json.Unmarshal(encoded, &older); err != nil {
		t.Fatalf("older client decode: %v", err)
	}
	if older.Dispatch == DispatchNotDispatched || older.Message != partial.Message || older.ExecutionID != "exec-1" {
		t.Fatalf("older client read %+v", older)
	}
}
