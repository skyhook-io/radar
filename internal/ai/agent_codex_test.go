package ai

import (
	"context"
	"encoding/json"
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/pkg/investigation"
)

// TestCodexParseStream_FormatPin locks the Codex `exec --json` JSONL schema we
// depend on, captured from a live MCP tool call: thread.started carries the
// resumable session id, mcp_tool_call items drive running/done steps (bare tool
// name, no prefix to strip), and the final agent_message is the report body.
func TestCodexParseStream_FormatPin(t *testing.T) {
	ref := testEvidenceRef('a', 'b')
	stream := strings.Join([]string{
		`{"type":"thread.started","thread_id":"019eef06-e99b-70f1-a25f-aba70f3ea57e"}`,
		`{"type":"turn.started"}`,
		`{"type":"item.completed","item":{"id":"r0","type":"reasoning","text":"checking pods"}}`,
		`{"type":"item.started","item":{"id":"item_0","type":"mcp_tool_call","server":"radar","tool":"diagnose","arguments":{"name":"x"},"status":"in_progress"}}`,
		`{"type":"item.completed","item":{"id":"item_0","type":"mcp_tool_call","server":"radar","tool":"diagnose","arguments":{"name":"x"},"result":{"content":[{"type":"text","text":"[[radar:evidence-ref=` + ref + `]]\n"},{"type":"text","text":"crashloop detail"}]},"status":"completed"}}`,
		"{\"type\":\"item.completed\",\"item\":{\"id\":\"item_1\",\"type\":\"agent_message\",\"text\":\"bad tag.\\n\\n```json\\n{\\\"root_cause\\\":\\\"bad tag\\\"}\\n```\"}}",
		`{"type":"turn.completed","usage":{"input_tokens":41789,"output_tokens":23}}`,
	}, "\n")

	var running, done bool
	var doneIsError *bool
	var thinking, doneResult, doneEvidenceRef, runningSummary string
	agent := &codexAgent{bin: "codex"}
	diag := agent.parseStream(strings.NewReader(stream), func(ev StreamEvent) {
		switch ev.Type {
		case "thinking":
			thinking += ev.Token
		case "step":
			if ev.Step == nil {
				return
			}
			switch ev.Step.Status {
			case "running":
				running = true
				runningSummary = ev.Step.Summary
				if ev.Step.Tool != "diagnose" {
					t.Errorf("unexpected tool name: %q", ev.Step.Tool)
				}
			case "done":
				done = true
				doneResult = ev.Step.Result
				doneEvidenceRef = ev.Step.EvidenceRef
				doneIsError = ev.Step.IsError
			}
		}
	})

	if !running || !done {
		t.Errorf("expected running+done steps; running=%v done=%v", running, done)
	}
	if thinking != "checking pods" {
		t.Errorf("expected reasoning→thinking %q, got %q", "checking pods", thinking)
	}
	if runningSummary == "" {
		t.Errorf("expected args preview on running step")
	}
	if !strings.Contains(doneResult, "crashloop detail") {
		t.Errorf("expected tool result preview on done step, got %q", doneResult)
	}
	if doneEvidenceRef != ref || strings.Contains(doneResult, "radar:evidence-ref") {
		t.Errorf("marker extraction result=%q ref=%q", doneResult, doneEvidenceRef)
	}
	if doneIsError == nil || *doneIsError {
		t.Errorf("completed Codex tool result should be confirmed success, got %v", doneIsError)
	}
	if diag.RootCause != "bad tag" {
		t.Errorf("root cause not parsed from agent_message: %q", diag.RootCause)
	}
	if diag.SessionID != "019eef06-e99b-70f1-a25f-aba70f3ea57e" {
		t.Errorf("session id (thread_id) not captured: %q", diag.SessionID)
	}
}

func TestCodexParseStreamPreservesUncappedProducerResultForValidation(t *testing.T) {
	ref := testEvidenceRef('a', 'b')
	payload := strings.Repeat("x", maxToolPayload+500)
	marked, err := json.Marshal(
		investigation.RefMarker(ref) + payload,
	)
	if err != nil {
		t.Fatal(err)
	}
	stream := `{"type":"item.completed","item":{"id":"large","type":"mcp_tool_call","tool":"get_resource","status":"completed","result":{"content":[{"type":"text","text":` + string(marked) + `}]}}}`

	var step *StepInfo
	agent := &codexAgent{bin: "codex"}
	agent.parseStream(strings.NewReader(stream), func(event StreamEvent) {
		if event.Step != nil {
			step = event.Step
		}
	})
	if step == nil || !step.Truncated || step.EvidenceRef != ref {
		t.Fatalf("oversized Codex result step = %+v", step)
	}
	if step.producerResult == nil || *step.producerResult != payload {
		t.Fatal("Codex adapter did not retain the exact uncapped producer result for validation")
	}
	wantResult, _ := capPayload(payload)
	if step.Result != wantResult {
		t.Fatal("Codex adapter retained an unexpected capped result")
	}
}

func TestCodexToolResultErrorState(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"item.completed","item":{"id":"ok","type":"mcp_tool_call","tool":"get_resource","status":"completed","result":{"content":[{"type":"text","text":"ready"}]}}}`,
		`{"type":"item.completed","item":{"id":"bad","type":"mcp_tool_call","tool":"get_resource","status":"failed","error":{"message":"permission denied"}}}`,
		`{"type":"item.completed","item":{"id":"marked-bad","type":"mcp_tool_call","tool":"get_resource","status":"failed","result":{"content":[{"type":"text","text":"[[radar:evidence-ref=` + testEvidenceRef('a', 'b') + `]]\n"},{"type":"text","text":"producer denied"}]},"error":{"message":"host repeated producer denied"}}}`,
		`{"type":"item.completed","item":{"id":"unknown","type":"mcp_tool_call","tool":"get_resource","status":"in_progress"}}`,
	}, "\n")

	type observed struct {
		isError *bool
		result  string
	}
	got := map[string]observed{}
	agent := &codexAgent{bin: "codex"}
	agent.parseStream(strings.NewReader(stream), func(ev StreamEvent) {
		if ev.Step != nil {
			got[ev.Step.ID] = observed{isError: ev.Step.IsError, result: ev.Step.Result}
		}
	})
	if got["ok"].isError == nil || *got["ok"].isError {
		t.Errorf("completed status = %v, want confirmed false", got["ok"].isError)
	}
	if got["bad"].isError == nil || !*got["bad"].isError {
		t.Errorf("failed status = %v, want confirmed true", got["bad"].isError)
	}
	if got["bad"].result != "permission denied" {
		t.Errorf("failed result = %q, want the producer's error message", got["bad"].result)
	}
	if got["marked-bad"].isError == nil || !*got["marked-bad"].isError || got["marked-bad"].result != "producer denied" {
		t.Errorf("marked failed result = %+v, want exact producer payload and confirmed error", got["marked-bad"])
	}
	if got["unknown"].isError != nil {
		t.Errorf("non-terminal status = %v, want unknown", got["unknown"].isError)
	}
}

// TestCodexExecutionProfiles pins the security-relevant difference between safeguarded
// and full-local: safeguarded drops the user's config + runs in an empty cwd; both
// modes keep the read-only sandbox.
func TestCodexExecutionProfiles(t *testing.T) {
	a := &codexAgent{bin: "codex"}
	ctx := context.Background()

	iso, cleanup, err := a.command(ctx, turnSpec{mcpURL: "http://localhost:1/mcp-readonly", prompt: "go", profile: ExecutionProfileSafeguarded})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	args := strings.Join(iso.Args, " ")
	if !strings.Contains(args, "--ignore-user-config") {
		t.Errorf("safeguarded mode must pass --ignore-user-config; got %q", args)
	}
	if !strings.Contains(args, "--sandbox read-only") {
		t.Errorf("safeguarded mode must keep --sandbox read-only; got %q", args)
	}
	if iso.Dir == "" {
		t.Error("safeguarded mode must run in a dedicated (empty) cwd")
	}
	if iso.Env == nil {
		t.Error("safeguarded mode must use a minimized env, not inherit nil")
	}

	my, cleanup2, err := a.command(ctx, turnSpec{mcpURL: "http://localhost:1/mcp-readonly", prompt: "go", profile: ExecutionProfileFullLocal})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup2()
	myArgs := strings.Join(my.Args, " ")
	if strings.Contains(myArgs, "--ignore-user-config") {
		t.Errorf("full-local mode must NOT drop user config; got %q", myArgs)
	}
	if !strings.Contains(myArgs, "--sandbox read-only") {
		t.Errorf("full-local mode must still keep --sandbox read-only; got %q", myArgs)
	}
	if my.Dir != "" {
		t.Error("full-local mode should inherit radar's cwd (no override)")
	}
	if _, _, err := a.command(ctx, turnSpec{profile: ""}); err == nil {
		t.Fatal("Codex must reject an empty profile rather than fail open")
	}
}

func TestCodexFullLocalUsesAppImageLaunchDir(t *testing.T) {
	launch := t.TempDir()
	defer func(orig func() string) { launchDir = orig }(launchDir)
	launchDir = func() string { return launch }
	a := &codexAgent{bin: "codex"}
	ctx := context.Background()

	my, cleanup, err := a.command(ctx, turnSpec{mcpURL: "http://localhost:1/mcp-readonly", prompt: "go", profile: ExecutionProfileFullLocal})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	if my.Dir != launch {
		t.Errorf("full-local in an AppImage: Dir = %q, want the launch directory %q", my.Dir, launch)
	}

	iso, cleanup2, err := a.command(ctx, turnSpec{mcpURL: "http://localhost:1/mcp-readonly", prompt: "go", profile: ExecutionProfileSafeguarded})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup2()
	if iso.Dir == "" || iso.Dir == launch {
		t.Errorf("safeguarded in an AppImage must keep its empty temp cwd; got %q", iso.Dir)
	}
}

// TestResolveAgentCodex pins binary-name routing to the Codex backend.
func TestResolveAgentCodex(t *testing.T) {
	cases := map[string]string{
		"codex":                   "codex",
		"/usr/local/bin/codex":    "codex",
		"Codex":                   "codex",
		"claude":                  "claude",
		"/opt/claude-code/claude": "claude",
	}
	for bin, want := range cases {
		if got := resolveAgent(bin).Name(); got != want {
			t.Errorf("resolveAgent(%q).Name() = %q, want %q", bin, got, want)
		}
	}
}

func TestCodexPromptGoesOverStdin(t *testing.T) {
	a := &codexAgent{bin: "codex"}
	prompt := "line one\nline two & 100% \"quoted\""
	for _, session := range []string{"", "0199-session"} {
		cmd, cleanup, err := a.command(context.Background(), turnSpec{
			mcpURL: "http://localhost:1/mcp-readonly", prompt: prompt, systemPrompt: "framing",
			sessionID: session, profile: ExecutionProfileFullLocal,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer cleanup()
		if last := cmd.Args[len(cmd.Args)-1]; last != "-" {
			t.Errorf("session %q: last arg = %q, want - (read the prompt from stdin)", session, last)
		}
		for _, arg := range cmd.Args {
			if strings.Contains(arg, "line one") {
				t.Errorf("session %q: prompt leaked into argv: %q", session, arg)
			}
		}
		if cmd.Stdin == nil {
			t.Fatalf("session %q: no stdin", session)
		}
		b, _ := io.ReadAll(cmd.Stdin)
		if got, want := string(b), "framing\n\n"+prompt; got != want {
			t.Errorf("session %q: stdin = %q, want %q", session, got, want)
		}
	}
}

// codex exec never asks for approval, so it refuses MCP tools marked
// destructive unless each is approved up front. Only an apply turn may approve
// them, and only the write tools Diagnose applies with.
func TestCodexApprovesWriteToolsOnlyOnApplyTurns(t *testing.T) {
	a := &codexAgent{bin: "codex"}
	for _, tc := range []struct {
		name  string
		spec  turnSpec
		apply bool
	}{
		{"apply", turnSpec{mcpURL: "http://localhost:1/mcp-apply", apply: true}, true},
		{"fresh read", turnSpec{mcpURL: "http://localhost:1/mcp-investigation?scope=x"}, false},
		{"resumed read", turnSpec{mcpURL: "http://localhost:1/mcp-investigation?scope=x", sessionID: "s1"}, false},
	} {
		for _, profile := range []ExecutionProfile{ExecutionProfileSafeguarded, ExecutionProfileFullLocal} {
			t.Run(tc.name+"/"+string(profile), func(t *testing.T) {
				spec := tc.spec
				spec.prompt, spec.profile = "go", profile
				cmd, cleanup, err := a.command(context.Background(), spec)
				if err != nil {
					t.Fatal(err)
				}
				defer cleanup()
				var approved []string
				for i := 0; i+1 < len(cmd.Args); i++ {
					if cmd.Args[i] == "-c" && strings.Contains(cmd.Args[i+1], "approval_mode") {
						approved = append(approved, cmd.Args[i+1])
					}
				}
				var want []string
				if tc.apply {
					for _, tool := range investigation.WriteTools {
						want = append(want, `mcp_servers.radar.tools.`+tool+`.approval_mode="approve"`)
					}
				}
				if !slices.Equal(approved, want) {
					t.Fatalf("approvals = %q, want %q", approved, want)
				}
				if tc.apply && !slices.Contains(approved, `mcp_servers.radar.tools.patch_resource.approval_mode="approve"`) {
					t.Fatalf("apply turn must approve patch_resource: %q", approved)
				}
			})
		}
	}
}
