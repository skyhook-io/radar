package ai

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/skyhook-io/radar/internal/investigationrefs"
	"github.com/skyhook-io/radar/pkg/investigation"
)

// writeCursorShim writes a fake cursor-agent that mimics a Cursor release where
// --trust was removed: --help lists only -f/--force/--yolo, passing --trust aborts
// with "unknown option '--trust'", a headless run with no trust flag aborts at the
// workspace-trust gate, and --force/-f/--yolo let the run emit stream-json.
func writeCursorShim(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("shell shim not portable to windows")
	}
	dir := t.TempDir()
	path := filepath.Join(dir, "cursor-agent")
	const script = `#!/bin/sh
if [ "$1" = "--help" ]; then
  printf '%s\n' 'Options:' '  -f, --force  Force allow commands unless explicitly denied' '  --yolo  Alias for --force' '  --sandbox <mode>  sandbox' '  --approve-mcps  approve mcps'
  exit 0
fi
trusted=""
for a in "$@"; do
  case "$a" in
    --trust) echo "error: unknown option '--trust'" >&2; exit 1 ;;
    --force|-f|--yolo) trusted=1 ;;
  esac
done
if [ -z "$trusted" ]; then
  echo "cursor-agent stopped unexpectedly: Workspace Trust Required" >&2
  exit 1
fi
echo '{"type":"system","subtype":"init","session_id":"sess-shim"}'
echo '{"type":"result","subtype":"success","is_error":false,"result":"ok"}'
exit 0
`
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return path
}

// Against a cursor-agent that advertises no --trust, command() must probe --help,
// pass --force alone, and the spawned run must clear the workspace-trust gate and
// produce stream-json — passing an unadvertised --trust aborts it with "unknown
// option", and passing no grant at all leaves it stuck at the gate.
func TestCursorForceGrantEndToEnd(t *testing.T) {
	a := &cursorAgent{bin: writeCursorShim(t)}
	cmd, cleanup, err := a.command(context.Background(), turnSpec{
		mcpURL: "http://localhost:9/mcp-readonly", prompt: "investigate",
		workdir: t.TempDir(), profile: ExecutionProfileFullLocal,
	})
	if err != nil {
		t.Fatalf("command(): %v", err)
	}
	defer cleanup()

	args := strings.Join(cmd.Args, " ")
	if strings.Contains(args, "--trust") || !strings.Contains(args, "--force") {
		t.Fatalf("expected --force fallback (no --trust); got %q", args)
	}
	out, runErr := cmd.CombinedOutput()
	if runErr != nil {
		t.Fatalf("run must succeed via --force; got %v\n%s", runErr, out)
	}
	if strings.Contains(string(out), "Workspace Trust Required") {
		t.Fatalf("run still hit the trust gate:\n%s", out)
	}
}

// TestCursorParseStream_FormatPin locks the Cursor `-p --output-format stream-json`
// JSONL schema we depend on, captured from a live MCP tool call: system/init carries
// the resumable session_id, thinking/delta is the reasoning channel, mcpToolCall
// items drive running/done steps (bare toolName, result nested at
// result.success.content[].text.text), and the result event carries the final report.
func TestCursorParseStream_FormatPin(t *testing.T) {
	ref := testEvidenceRef('a', 'b')
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-abc","model":"GPT-5.5"}`,
		`{"type":"user","message":{"content":[{"type":"text","text":"investigate"}]}}`,
		`{"type":"thinking","subtype":"delta","text":"checking "}`,
		`{"type":"thinking","subtype":"delta","text":"pods"}`,
		`{"type":"tool_call","subtype":"started","tool_call":{"toolCallId":"call_1","mcpToolCall":{"args":{"toolName":"get_resource","args":{"namespace":"dev"}}}}}`,
		`{"type":"tool_call","subtype":"completed","tool_call":{"toolCallId":"call_1","mcpToolCall":{"args":{"toolName":"get_resource","args":{"namespace":"dev"}},"result":{"success":{"isError":false,"content":[{"text":{"text":"[[radar:evidence-ref=` + ref + `]]\n"}},{"text":{"text":"crashloop detail"}}]}}}}}`,
		`{"type":"assistant","message":{"content":[{"type":"text","text":"bad tag."}]}}`,
		"{\"type\":\"result\",\"subtype\":\"success\",\"is_error\":false,\"result\":\"bad tag.\\n\\n```json\\n{\\\"root_cause\\\":\\\"bad tag\\\"}\\n```\"}",
	}, "\n")

	var running, done bool
	var doneIsError *bool
	var thinking, doneResult, doneEvidenceRef, runningSummary, readyModel string
	agent := &cursorAgent{bin: "cursor-agent"}
	diag := agent.parseStream(strings.NewReader(stream), func(ev StreamEvent) {
		switch ev.Type {
		case "phase":
			if ev.Phase == "ready" {
				readyModel = ev.Model
			}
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
				if ev.Step.Tool != "get_resource" {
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
		t.Errorf("expected thinking deltas joined %q, got %q", "checking pods", thinking)
	}
	if runningSummary == "" {
		t.Errorf("expected args preview on running step")
	}
	if !strings.Contains(doneResult, "crashloop detail") {
		t.Errorf("expected nested tool result on done step, got %q", doneResult)
	}
	if doneEvidenceRef != ref || strings.Contains(doneResult, "radar:evidence-ref") {
		t.Errorf("marker extraction result=%q ref=%q", doneResult, doneEvidenceRef)
	}
	if doneIsError == nil || *doneIsError {
		t.Errorf("Cursor success envelope should be confirmed success, got %v", doneIsError)
	}
	if diag.RootCause != "bad tag" {
		t.Errorf("root cause not parsed from result event: %q", diag.RootCause)
	}
	if diag.SessionID != "sess-abc" {
		t.Errorf("session id (system/init) not captured: %q", diag.SessionID)
	}
	if readyModel != "GPT-5.5" {
		t.Errorf("ready phase model (system/init) = %q, want GPT-5.5", readyModel)
	}
}

func TestCursorParseStreamPreservesUncappedProducerResultForValidation(t *testing.T) {
	ref := testEvidenceRef('a', 'b')
	payload := strings.Repeat("x", maxToolPayload+500)
	marked, err := json.Marshal(
		investigation.RefMarker(ref) + payload,
	)
	if err != nil {
		t.Fatal(err)
	}
	stream := `{"type":"tool_call","subtype":"completed","tool_call":{"toolCallId":"large","mcpToolCall":{"args":{"toolName":"get_resource"},"result":{"success":{"isError":false,"content":[{"text":{"text":` + string(marked) + `}}]}}}}}`

	var step *StepInfo
	agent := &cursorAgent{bin: "cursor-agent"}
	agent.parseStream(strings.NewReader(stream), func(event StreamEvent) {
		if event.Step != nil {
			step = event.Step
		}
	})
	if step == nil || !step.Truncated || step.EvidenceRef != ref {
		t.Fatalf("oversized Cursor result step = %+v", step)
	}
	if step.producerResult == nil || *step.producerResult != payload {
		t.Fatal("Cursor adapter did not retain the exact uncapped producer result for validation")
	}
	wantResult, _ := capPayload(payload)
	if step.Result != wantResult {
		t.Fatal("Cursor adapter retained an unexpected capped result")
	}
}

func TestCursorToolResultErrorState(t *testing.T) {
	tests := []struct {
		name       string
		resultJSON string
		wantError  bool
		wantText   []string
	}{
		{
			name:       "success",
			resultJSON: `{"success":{"isError":false,"content":[{"text":{"text":"resource detail"}}]}}`,
			wantText:   []string{"resource detail"},
		},
		{
			name:       "successful envelope carrying MCP error",
			resultJSON: `{"success":{"isError":true,"content":[{"text":{"text":"MCP returned an error"}}]}}`,
			wantError:  true,
			wantText:   []string{"MCP returned an error"},
		},
		{
			name:       "error",
			resultJSON: `{"error":{"error":"transport failed"}}`,
			wantError:  true,
			wantText:   []string{"transport failed"},
		},
		{
			name:       "rejected",
			resultJSON: `{"rejected":{"reason":"operator rejected it","isReadonly":true}}`,
			wantError:  true,
			wantText:   []string{"operator rejected it", "read-only tool"},
		},
		{
			name:       "permission denied",
			resultJSON: `{"permissionDenied":{"error":"policy denied access","isReadonly":true}}`,
			wantError:  true,
			wantText:   []string{"policy denied access", "read-only tool"},
		},
		{
			name:       "tool not found",
			resultJSON: `{"toolNotFound":{"name":"get_missing","availableTools":["get_resource","get_events"]}}`,
			wantError:  true,
			wantText:   []string{"get_missing", "get_resource", "get_events"},
		},
		{
			name:       "server not found",
			resultJSON: `{"serverNotFound":{"name":"missing-server","availableServers":["radar","grafana"]}}`,
			wantError:  true,
			wantText:   []string{"missing-server", "radar", "grafana"},
		},
		{
			name:       "approved",
			resultJSON: `{"approved":{}}`,
			wantText:   []string{"approved"},
		},
	}

	agent := &cursorAgent{bin: "cursor-agent"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			line := `{"type":"tool_call","subtype":"completed","tool_call":{"toolCallId":"result","mcpToolCall":{"args":{"toolName":"get_resource"},"result":` + tt.resultJSON + `}}}`
			var got *StepInfo
			agent.parseStream(strings.NewReader(line), func(ev StreamEvent) {
				if ev.Step != nil {
					got = ev.Step
				}
			})
			if got == nil {
				t.Fatal("completed MCP call did not emit a step")
			}
			if got.IsError == nil || *got.IsError != tt.wantError {
				t.Fatalf("IsError = %v, want confirmed %v", got.IsError, tt.wantError)
			}
			for _, want := range tt.wantText {
				if !strings.Contains(got.Result, want) {
					t.Errorf("result = %q, want producer payload %q", got.Result, want)
				}
			}
		})
	}

	unknown := `{"type":"tool_call","subtype":"completed","tool_call":{"toolCallId":"unknown","mcpToolCall":{"args":{"toolName":"get_resource"}}}}`
	var unknownState *bool
	agent.parseStream(strings.NewReader(unknown), func(ev StreamEvent) {
		if ev.Step != nil {
			unknownState = ev.Step.IsError
		}
	})
	if unknownState != nil {
		t.Errorf("missing result envelope = %v, want unknown", unknownState)
	}
}

// TestCursorParseStream_ErrorResultNotVerdict ensures a failed turn (is_error:true)
// does not get its error string promoted to the investigation conclusion — the run should
// surface failure (via exit code), not render an error message as a root cause.
func TestCursorParseStream_ErrorResultNotVerdict(t *testing.T) {
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-err"}`,
		"{\"type\":\"result\",\"subtype\":\"error\",\"is_error\":true,\"result\":\"```json\\n{\\\"root_cause\\\":\\\"should NOT surface\\\"}\\n```\"}",
	}, "\n")
	agent := &cursorAgent{bin: "cursor-agent"}
	diag := agent.parseStream(strings.NewReader(stream), func(ev StreamEvent) {})
	if diag.RootCause != "" {
		t.Errorf("error-result must not become a conclusion; got rootCause=%q", diag.RootCause)
	}
	if diag.SessionID != "sess-err" {
		t.Errorf("session id should still be captured on a failed turn: %q", diag.SessionID)
	}
}

// TestCursorCommandFlags pins the headless containment flags and per-run workspace:
// stream-json output, sandboxed shell, MCP auto-approval, a workspace-local
// mcp.json pointed at radar, and --resume only on a continued session.
func TestCursorCommandFlags(t *testing.T) {
	a := &cursorAgent{bin: "cursor-agent", approvalKnown: true, approvalArgs: []string{"--force", "--trust"}}
	dir := t.TempDir()
	const url = "http://localhost:9/mcp-readonly"

	cmd, cleanup, err := a.command(context.Background(), turnSpec{
		mcpURL: url, prompt: "go", workdir: dir, model: "sonnet-4.5",
		profile: ExecutionProfileFullLocal,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	args := strings.Join(cmd.Args, " ")
	for _, want := range []string{
		"-p", "--output-format stream-json", "--sandbox enabled",
		"--approve-mcps", "--force", "--trust", "--workspace " + dir, "--model sonnet-4.5",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("expected flag %q in args; got %q", want, args)
		}
	}
	if strings.Contains(args, "--resume") {
		t.Errorf("fresh session must not pass --resume; got %q", args)
	}
	if cmd.Dir != dir {
		t.Errorf("cmd.Dir = %q, want the per-run workdir %q", cmd.Dir, dir)
	}
	if want := append(os.Environ(), cursorResultCapEnv); !slices.Equal(cmd.Env, want) {
		t.Error("cursor must inherit the full env (auth lives under ~/.cursor), plus only the result cap")
	}

	// The workspace-local MCP config must point Cursor at radar's mount.
	cfgPath := filepath.Join(dir, ".cursor", "mcp.json")
	b, err := os.ReadFile(cfgPath)
	if err != nil {
		t.Fatalf("expected mcp.json at %s: %v", cfgPath, err)
	}
	var cfg struct {
		MCPServers map[string]struct {
			URL string `json:"url"`
		} `json:"mcpServers"`
	}
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatalf("mcp.json not valid JSON: %v", err)
	}
	if cfg.MCPServers["radar"].URL != url {
		t.Errorf("mcp.json radar url = %q, want %q", cfg.MCPServers["radar"].URL, url)
	}

	// A continued session passes --resume <id>.
	resumed, cleanup2, err := a.command(context.Background(), turnSpec{
		mcpURL: url, prompt: "more", workdir: dir, sessionID: "sess-xyz",
		profile: ExecutionProfileFullLocal,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup2()
	if !strings.Contains(strings.Join(resumed.Args, " "), "--resume sess-xyz") {
		t.Errorf("continued session must pass --resume sess-xyz; got %q", resumed.Args)
	}
}

// Only the flags the installed CLI actually supports may be passed — an
// unsupported one aborts the run with "unknown option". A Cursor advertising the
// force grant alone gets exactly that one.
func TestCursorCommandPassesOnlySupportedApprovalFlags(t *testing.T) {
	for _, tc := range []struct {
		name     string
		resolved []string
		absent   string
	}{
		{"force only", []string{"--force"}, "--trust"},
		{"yolo only", []string{"--yolo"}, "--trust"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &cursorAgent{bin: "cursor-agent", approvalKnown: true, approvalArgs: tc.resolved}
			cmd, cleanup, err := a.command(context.Background(), turnSpec{
				mcpURL: "http://localhost:9/mcp-readonly", prompt: "go", workdir: t.TempDir(),
				profile: ExecutionProfileFullLocal,
			})
			if err != nil {
				t.Fatal(err)
			}
			defer cleanup()
			args := strings.Join(cmd.Args, " ")
			if strings.Contains(args, tc.absent) {
				t.Errorf("must not pass unsupported %s: %q", tc.absent, args)
			}
			if !strings.Contains(args, tc.resolved[0]) {
				t.Errorf("must pass supported %s: %q", tc.resolved[0], args)
			}
		})
	}
}

// A CLI advertising --trust but no force grant must be refused, not spawned: trust
// clears the workspace gate, so the run starts, auto-denies every MCP call and
// ends with no evidence — the failure this whole resolver exists to prevent.
// Guards against future flag churn renaming or relocating --force/--yolo.
func TestCursorCommandErrorsWhenTrustGrantIsAlone(t *testing.T) {
	for _, tc := range []struct {
		name     string
		resolved []string
	}{
		{"no approval flag at all", nil},
		{"trust only", []string{"--trust"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &cursorAgent{bin: "cursor-agent", approvalKnown: true, approvalArgs: tc.resolved}
			_, _, err := a.command(context.Background(), turnSpec{
				mcpURL: "http://localhost:9/mcp-readonly", prompt: "go", workdir: t.TempDir(),
				profile: ExecutionProfileFullLocal,
			})
			if err == nil || !strings.Contains(err.Error(), "tool-approval flag") {
				t.Fatalf("resolved %v = %v, want tool-approval-flag error", tc.resolved, err)
			}
		})
	}
}

func TestCursorCommandRejectsUnsupportedProfile(t *testing.T) {
	a := &cursorAgent{bin: "cursor-agent", approvalKnown: true, approvalArgs: []string{"--force"}}
	if _, _, err := a.command(context.Background(), turnSpec{
		mcpURL: "http://localhost:9/mcp-readonly", prompt: "go",
		profile: ExecutionProfileSafeguarded,
	}); err == nil {
		t.Fatal("Cursor must reject safeguarded on a CLI with no permission rules")
	}
}

// The option lines of a cursor-agent that has permission rules. It lists none of
// --force, --yolo, --trust, --approve-mcps or --workspace, and still takes them.
const cursorModernHelp = `Usage: grok [OPTIONS] [PROMPT]... [COMMAND]

Options:
      --allow <RULE>
          Permission allow rule (compat aliases: --allowedTools, --allowed-tools)
      --always-approve
          Auto-approve all tool executions
      --cwd <CWD>
          Working directory
      --deny <RULE>
          Permission deny rule (compat alias: --disallowedTools)
      --no-memory
          Disable cross-session memory for this process
      --output-format <OUTPUT_FORMAT>
          Output format for headless mode
  -p, --single [<PROMPT>]
          Single-turn prompt. Prints the response to stdout and exits
      --permission-mode <MODE>
          Permission mode [possible values: default, acceptEdits, auto, dontAsk, bypassPermissions, plan]
      --sandbox <PROFILE>
          Sandbox profile for filesystem and network access
      --tools <TOOLS>
          Built-in tools to allow (comma-separated, repeatable; the lists join)
`

func modernCursorAgent() *cursorAgent {
	return &cursorAgent{
		bin: "cursor-agent", approvalKnown: true,
		approvalArgs: cursorHelpApprovalFlags(cursorModernHelp), help: cursorModernHelp,
	}
}

func TestCursorHelpSafeguards(t *testing.T) {
	if !cursorHelpSafeguards(cursorModernHelp) {
		t.Error("a CLI listing permission mode, allow, deny and tools must offer safeguards")
	}
	if got := cursorHelpApprovalFlags(cursorModernHelp); !slices.Equal(got, []string{"--always-approve", "--trust"}) {
		t.Errorf("approval flags = %v, want the renamed grant plus the unlisted --trust", got)
	}
	for _, help := range []string{
		"Options:\n  -f, --force  Force allow\n  --trust  Trust the workspace\n",
		strings.Replace(cursorModernHelp, "      --deny <RULE>", "      --denied <RULE>", 1),
		"Pass --permission-mode, --allow, --deny and --tools to limit a run.",
	} {
		if cursorHelpSafeguards(help) {
			t.Errorf("help %q must not offer safeguards", help)
		}
	}
}

func TestCursorCommandSafeguarded(t *testing.T) {
	dir := t.TempDir()
	build := func(apply bool) *exec.Cmd {
		t.Helper()
		cmd, cleanup, err := modernCursorAgent().command(context.Background(), turnSpec{
			mcpURL: "http://localhost:9/mcp-investigation", prompt: "go", workdir: dir,
			profile: ExecutionProfileSafeguarded, apply: apply,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(cleanup)
		return cmd
	}
	// The server the run's config registers, which the rules must name: a
	// "radar" from the user's own settings would otherwise take its place.
	server := func() string {
		t.Helper()
		b, err := os.ReadFile(filepath.Join(dir, ".cursor", "mcp.json"))
		if err != nil {
			t.Fatal(err)
		}
		var cfg struct {
			MCPServers map[string]struct{ URL string } `json:"mcpServers"`
		}
		if err := json.Unmarshal(b, &cfg); err != nil || len(cfg.MCPServers) != 1 {
			t.Fatalf("mcp.json = %s (%v)", b, err)
		}
		for name := range cfg.MCPServers {
			if !regexp.MustCompile(`^radar[0-9a-f]{12}$`).MatchString(name) {
				t.Fatalf("server name = %q, want radar plus 12 hex digits", name)
			}
			return name
		}
		return ""
	}
	cmd := build(false)
	name := server()
	args := strings.Join(cmd.Args, " ")
	if strings.Contains(args, "MCPTool(radar__") {
		t.Errorf("a server named radar must not be allowed; got %q", args)
	}
	for _, want := range []string{
		"--cwd " + dir, "--trust", "--permission-mode dontAsk", "--tools todo_write", "--no-memory",
		"--allow MCPTool(" + name + "__get_resource)", "--deny MCPTool([!r]*)", "--deny MCPTool(" + name + "_[!_]*)",
		"--deny Bash", "--deny Read", "--deny Edit", "--deny Write", "--deny Grep", "--deny Glob",
		"--deny WebFetch", "--deny WebSearch", "--deny Agent",
	} {
		if !strings.Contains(args, want) {
			t.Errorf("expected %q in args; got %q", want, args)
		}
	}
	for _, grant := range []string{"--always-approve", "--force", "--yolo", "--approve-mcps", "--workspace"} {
		if slices.Contains(cmd.Args, grant) {
			t.Errorf("a safeguarded run must not pass %s; got %q", grant, args)
		}
	}
	if !slices.Contains(cmd.Env, cursorResultCapEnv) {
		t.Error("Cursor's MCP result cap must cover any result Radar retains")
	}
	if !slices.Contains(cmd.Env, "GROK_AUTO_PERMISSION_MODE=0") {
		t.Error("a safeguarded run must switch off Cursor's auto-review mode")
	}
	write := "MCPTool(" + name + "__" + investigation.WriteTools[0] + ")"
	if slices.Contains(cmd.Args, write) {
		t.Errorf("an investigation turn must not allow %s", write)
	}
	applyArgs := build(true).Args
	if write = "MCPTool(" + server() + "__" + investigation.WriteTools[0] + ")"; !slices.Contains(applyArgs, write) {
		t.Errorf("an apply turn must allow %s", write)
	}
}

func TestCursorCommandFullLocalOnModernCLI(t *testing.T) {
	dir := t.TempDir()
	cmd, cleanup, err := modernCursorAgent().command(context.Background(), turnSpec{
		mcpURL: "http://localhost:9/mcp-investigation", prompt: "go", workdir: dir,
		profile: ExecutionProfileFullLocal,
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	args := strings.Join(cmd.Args, " ")
	for _, want := range []string{"--always-approve", "--trust", "--cwd " + dir} {
		if !strings.Contains(args, want) {
			t.Errorf("expected %q in args; got %q", want, args)
		}
	}
	for _, flag := range []string{"--force", "--permission-mode", "--allow", "--approve-mcps"} {
		if slices.Contains(cmd.Args, flag) {
			t.Errorf("full-local on this CLI must not pass %s; got %q", flag, args)
		}
	}
	if want := append(os.Environ(), cursorResultCapEnv); !slices.Equal(cmd.Env, want) {
		t.Error("full-local must inherit the environment, plus only the result cap")
	}
}

// Every MCP tool outside Radar's server matches a deny rule, and no Radar tool does.
func TestCursorDenyOtherMCPRules(t *testing.T) {
	rules := cursorDenyOtherMCPRules("radar__")
	denied := func(tool string) bool {
		for _, rule := range rules {
			pattern := strings.TrimSuffix(strings.TrimPrefix(rule, "MCPTool("), ")")
			if ok, err := path.Match(strings.ReplaceAll(pattern, "[!", "[^"), tool); err != nil {
				t.Fatalf("rule %q: %v", rule, err)
			} else if ok {
				return true
			}
		}
		return false
	}
	for _, tool := range []string{
		"linear__list_issues", "playwright__browser_click", "r__x", "ra__x", "rad__x", "rada__x",
		"radar_x__delete", "radarx__delete", "Radar__get_resource", "xradar__get_resource",
	} {
		if !denied(tool) {
			t.Errorf("%s is outside Radar's server and must be denied", tool)
		}
	}
	for _, tool := range []string{"radar__get_resource", "radar__manage_workload", "radar___x"} {
		if denied(tool) {
			t.Errorf("%s is Radar's own tool and must not be denied", tool)
		}
	}
}

// The function-call shape a cursor-agent with permission rules emits, taken from
// real runs: a Radar call that ran, one refused for want of approval, and calls
// to other servers, one of them the user's own "radar".
func TestCursorParseStream_FunctionCallShape(t *testing.T) {
	ref := testEvidenceRef('c', 'd')
	okOutput, _ := json.Marshal("[[radar:evidence-ref=" + ref + "]]\n[{\"name\":\"default\"}]")
	stream := strings.Join([]string{
		`{"type":"system","subtype":"init","session_id":"sess-fn","model":"grok-4.7","permissionMode":"default"}`,
		`{"type":"tool_call","subtype":"started","call_id":"call-1\nfc_1","tool_call":{"function":{"name":"use_tool","arguments":"{\"tool_name\":\"radar0a1b2c3d4e5f__list_namespaces\",\"tool_input\":{\"limit\":5}}"},"startedAtMs":"1"},"session_id":"sess-fn"}`,
		`{"type":"tool_call","subtype":"completed","call_id":"call-1\nfc_1","tool_call":{"function":{"name":"use_tool","arguments":"{\"tool_name\":\"radar0a1b2c3d4e5f__list_namespaces\",\"tool_input\":{\"limit\":5}}","result":{"success":{"type":"MCP","tool_name":"list_namespaces","server_name":"radar","output":{"OkayOutput":` + string(okOutput) + `}}}}},"session_id":"sess-fn"}`,
		`{"type":"tool_call","subtype":"started","call_id":"call-2","tool_call":{"function":{"name":"use_tool","arguments":"{\"tool_name\":\"radar0a1b2c3d4e5f__get_events\",\"tool_input\":{}}"}},"session_id":"sess-fn"}`,
		`{"type":"tool_call","subtype":"completed","call_id":"call-2","tool_call":{"function":{"name":"use_tool","arguments":"{\"tool_name\":\"radar0a1b2c3d4e5f__get_events\",\"tool_input\":{}}","result":{"error":[{"type":"content","content":{"type":"text","text":"User rejected MCP: radar-get_events - No one can approve this action in a non-interactive session, so it was not run. Do not retry it."}}]}}},"session_id":"sess-fn"}`,
		`{"type":"tool_call","subtype":"started","call_id":"call-3","tool_call":{"function":{"name":"use_tool","arguments":"{\"tool_name\":\"linear__list_issues\",\"tool_input\":{}}"}},"session_id":"sess-fn"}`,
		`{"type":"tool_call","subtype":"started","call_id":"call-5","tool_call":{"function":{"name":"use_tool","arguments":"{\"tool_name\":\"radar__delete_resource\",\"tool_input\":{}}"}},"session_id":"sess-fn"}`,
		`{"type":"tool_call","subtype":"started","call_id":"call-4","tool_call":{"function":{"name":"read_file","arguments":"{\"path\":\"/etc/hosts\"}"}},"session_id":"sess-fn"}`,
		`{"type":"result","subtype":"success","is_error":false,"result":"done","session_id":"sess-fn"}`,
	}, "\n")

	var steps []StepInfo
	spec := turnSpec{profile: ExecutionProfileSafeguarded, workdir: "/run/dir"}
	stream = strings.ReplaceAll(stream, "radar0a1b2c3d4e5f", cursorRunServer(spec))
	diag := (&cursorAgent{bin: "cursor-agent"}).parseTurnStream(spec, strings.NewReader(stream), func(ev StreamEvent) {
		if ev.Type == "step" && ev.Step != nil {
			steps = append(steps, *ev.Step)
		}
	})
	if diag.SessionID != "sess-fn" {
		t.Errorf("session id = %q", diag.SessionID)
	}
	if len(steps) != 4 {
		t.Fatalf("steps = %d, want the two Radar calls' running and done; got %+v", len(steps), steps)
	}
	run, done, refused := steps[0], steps[1], steps[3]
	if run.ID != "call-1\nfc_1" || run.Tool != "list_namespaces" || run.Status != "running" || !strings.Contains(run.Summary, "limit") {
		t.Errorf("running step = %+v", run)
	}
	if done.ID != run.ID || done.Status != "done" || done.EvidenceRef != ref || done.Result != `[{"name":"default"}]` {
		t.Errorf("done step = %+v", done)
	}
	if done.IsError == nil || *done.IsError {
		t.Errorf("a call that ran must be a confirmed success, got %v", done.IsError)
	}
	if refused.Tool != "get_events" || refused.IsError == nil || !*refused.IsError || !strings.Contains(refused.Result, "No one can approve") {
		t.Errorf("refused step = %+v", refused)
	}
	// Cursor exits zero after a refusal, so the runner needs its text to fail a
	// turn that reached no verdict.
	if !cursorApprovalRefused(diag.cliErrText) {
		t.Errorf("cliErrText = %q, want the refusal", diag.cliErrText)
	}
}

func TestCursorRunServer(t *testing.T) {
	safe := turnSpec{profile: ExecutionProfileSafeguarded, workdir: "/run/a", mcpURL: "http://x/1"}
	name := cursorRunServer(safe)
	if !regexp.MustCompile(`^radar[0-9a-f]{12}$`).MatchString(name) {
		t.Fatalf("server name = %q, want radar plus 12 hex digits", name)
	}
	// A follow-up resumes the session that learned the tools under this name.
	next := safe
	next.mcpURL, next.sessionID = "http://x/2", "sess"
	if cursorRunServer(next) != name {
		t.Error("every turn of a run must use the same server name")
	}
	other := safe
	other.workdir = "/run/b"
	if cursorRunServer(other) == name {
		t.Error("another run must get another server name")
	}
	if got := cursorRunServer(turnSpec{profile: ExecutionProfileFullLocal, workdir: "/run/a"}); got != "radar" {
		t.Errorf("full-local server name = %q, want radar", got)
	}
}

func TestCursorCommandRejectsInconclusiveApprovalProbe(t *testing.T) {
	a := &cursorAgent{bin: filepath.Join(t.TempDir(), "missing-cursor-agent")}
	if _, _, err := a.command(context.Background(), turnSpec{
		mcpURL: "http://localhost:9/mcp-readonly", prompt: "go",
		workdir: t.TempDir(), profile: ExecutionProfileFullLocal,
	}); err == nil || !strings.Contains(err.Error(), "capability probe") {
		t.Fatalf("inconclusive probe = %v, want capability-probe error", err)
	}
}

func TestCursorHelpApprovalFlags(t *testing.T) {
	// The two grants are independent — trust clears the workspace gate, force
	// auto-approves MCP tool calls — so a CLI offering both gets both.
	both := "  -f, --force  Force allow commands unless explicitly denied\n  --yolo  Alias for --force\n  --trust  Trust the current workspace"
	if got := cursorHelpApprovalFlags(both); !slices.Equal(got, []string{"--force", "--trust"}) {
		t.Fatalf("expected both grants, got %v", got)
	}
	// Only one advertised => only that one; passing the other aborts the run.
	for help, want := range map[string][]string{
		"  -f, --force  Force allow commands unless explicitly denied": {"--force"},
		"  --yolo  Alias for --force (Run Everything)":                 {"--yolo"},
		"  --trust  Trust the current workspace without prompting":     {"--trust"},
	} {
		if got := cursorHelpApprovalFlags(help); !slices.Equal(got, want) {
			t.Fatalf("from %q: got %v, want %v", help, got, want)
		}
	}
	// Neither a real trust nor a force flag => empty (caller errors).
	for _, help := range []string{
		"  --trusted-domains  Trust listed domains",
		"  --no-trust  Disable workspace trust",
		"Removed: --trust is no longer supported",
		"  --enforce  something unrelated",
	} {
		if got := cursorHelpApprovalFlags(help); len(got) != 0 {
			t.Fatalf("must not infer an approval flag from %q, got %v", help, got)
		}
	}
	// The parser reports what is advertised; sufficiency is a separate question.
	// Only the force grant approves MCP tool calls, so trust alone is not enough.
	for _, tc := range []struct {
		flags []string
		want  bool
	}{
		{[]string{"--force", "--trust"}, true},
		{[]string{"--force"}, true},
		{[]string{"--yolo"}, true},
		{[]string{"--trust"}, false},
		{nil, false},
	} {
		if got := hasCursorForceGrant(tc.flags); got != tc.want {
			t.Errorf("hasCursorForceGrant(%v) = %v, want %v", tc.flags, got, tc.want)
		}
	}
}

// TestResolveAgentCursor pins binary-name routing to the Cursor backend.
func TestResolveAgentCursor(t *testing.T) {
	cases := map[string]string{
		"cursor-agent":                     "cursor-agent",
		"/Users/x/.local/bin/cursor-agent": "cursor-agent",
		"codex":                            "codex",
		"claude":                           "claude",
	}
	for bin, want := range cases {
		if got := resolveAgent(bin).Name(); got != want {
			t.Errorf("resolveAgent(%q).Name() = %q, want %q", bin, got, want)
		}
	}
}

func TestCursorSafeguardsAvailableFollowsTheProbe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script shim")
	}
	cases := []struct {
		name, help string
		want       bool
	}{
		{"permission rules", cursorModernHelp, true},
		{"no permission rules", "  -f, --force  Force allow commands\n", false},
		// Not an older CLI: the run fails until the probe answers.
		{"no answer", "", true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "cursor-agent")
			script := "#!/bin/sh\ncat <<'EOF'\n" + c.help + "\nEOF\n"
			if c.help == "" {
				script = "#!/bin/sh\necho 'cannot start'\nexit 1\n"
			}
			if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
				t.Fatal(err)
			}
			t.Setenv("RADAR_AI_CLI_BIN", bin)
			if got := cursorSafeguardsAvailable(); got != c.want {
				t.Errorf("cursorSafeguardsAvailable() = %v, want %v", got, c.want)
			}
		})
	}
}

func TestCursorHelpTextRemembersAFailedProbe(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script shim")
	}
	dir := t.TempDir()
	bin, calls := filepath.Join(dir, "cursor-agent"), filepath.Join(dir, "calls")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\necho x >> '"+calls+"'\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := cursorHelpText(bin); err == nil {
			t.Fatal("a failing probe must report an error")
		}
	}
	if got, _ := os.ReadFile(calls); strings.Count(string(got), "x") != 1 {
		t.Errorf("the CLI was asked %d times, want once", strings.Count(string(got), "x"))
	}
}

func TestCursorResultCapCoversRetainedResults(t *testing.T) {
	_, v, _ := strings.Cut(cursorResultCapEnv, "=")
	if n, err := strconv.Atoi(v); err != nil || n < 4*maxToolPayload {
		t.Errorf("cap = %q, want at least the bytes of the largest result Radar retains", v)
	}
}

// Cursor reports a refused call in the call's result and exits zero. With no
// verdict the turn must fail with the refusal, not end as an empty answer.
func TestDiagnoseStream_CursorRefusalInTheStream(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell-script shim")
	}
	isolateHome(t)
	stubCursorSafeguards(t, true)
	bin := filepath.Join(t.TempDir(), "cursor-agent")
	script := `#!/bin/sh
case " $* " in *" --help "*) cat <<'HELP'
` + cursorModernHelp + `
HELP
exit 0;; esac
n=$(sed 's/.*"\(radar[0-9a-f]*\)".*/\1/' .cursor/mcp.json)
printf '%s\n' '{"type":"tool_call","subtype":"completed","call_id":"c1","tool_call":{"function":{"name":"use_tool","arguments":"{\"tool_name\":\"'"$n"'__issues\",\"tool_input\":{}}","result":{"error":[{"type":"content","content":{"type":"text","text":"User rejected MCP: issues - No one can approve this action in a non-interactive session, so it was not run."}}]}}}}'
printf '%s\n' '{"type":"result","subtype":"success","is_error":false,"result":"I could not look.","session_id":"s"}'
`
	if err := os.WriteFile(bin, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	d, err := New(bin, investigationrefs.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	_, err = d.DiagnoseStream(context.Background(), Request{
		Kind: "Pod", Namespace: "ns", Name: "p", MCPAddress: "localhost:1",
		EvidenceScope: strings.Repeat("a", 26), Profile: ExecutionProfileSafeguarded,
		WorkDir: t.TempDir(),
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "Cursor refused a tool call") {
		t.Fatalf("err = %v, want the refusal", err)
	}
}
