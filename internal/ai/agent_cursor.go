package ai

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/skyhook-io/radar/internal/desktopenv"
	"github.com/skyhook-io/radar/pkg/investigation"
)

// cursorAgent drives the Cursor CLI (`cursor-agent -p`) in one of two ways.
//
// Full-local passes Cursor its approve-everything grant, which headless MCP calls
// need on CLIs with no permission rules. That grant also approves Cursor's
// built-in tools and every MCP server it loaded, the user's global ones included.
// --sandbox enabled is still requested, but Cursor's tools can write outside the
// supplied workspace, so neither it nor the throwaway workspace is treated as a
// security boundary. This exposure is explicit in the versioned full-local
// consent surface.
//
// Safeguarded exists only on a CLI that advertises permission rules (see
// cursorHelpSafeguards). It needs no approve-everything grant, so it also runs
// where a team policy turns that grant off.
//
// Cursor's --resume is workspace-scoped, so every turn of a run must share one
// workspace dir (RunManager supplies a stable per-run dir via turnSpec).
type cursorAgent struct {
	bin string

	approvalMu    sync.Mutex
	approvalKnown bool     // approvalArgs and help are pinned rather than probed
	approvalArgs  []string // resolved approval flags, e.g. {"--force", "--trust"}
	help          string   // the --help text approvalArgs came from
}

func (a *cursorAgent) Name() string { return "cursor-agent" }

func (a *cursorAgent) Path() string { return a.bin }

func (a *cursorAgent) SigninCmd() string { return "cursor-agent login" }

func (a *cursorAgent) command(ctx context.Context, s turnSpec) (*exec.Cmd, func(), error) {
	switch s.profile {
	case ExecutionProfileSafeguarded, ExecutionProfileFullLocal:
	default:
		return nil, nil, fmt.Errorf("ai: Cursor Agent does not support execution profile %q", s.profile)
	}
	// An unsupported flag aborts the run, so every optional one comes from
	// probing --help.
	approvalArgs, err := a.resolveApprovalFlags()
	help := a.probedHelp()
	safeguarded := s.profile == ExecutionProfileSafeguarded
	switch {
	case safeguarded && help == "" && err != nil:
		return nil, nil, err
	case safeguarded && !cursorHelpSafeguards(help):
		return nil, nil, errNoCursorSafeguards
	case !safeguarded && err != nil:
		return nil, nil, err
	}
	// Cursor has no system-prompt flag; the framing rides on the first turn's
	// prompt (the resumed session already carries it).
	prompt := s.prompt
	if s.systemPrompt != "" {
		prompt = s.systemPrompt + "\n\n" + prompt
	}

	workdir := s.workdir
	cleanup := func() {}
	if workdir == "" {
		// One-shot (non-RunManager) use: a fresh throwaway workspace, removed after.
		dir, err := os.MkdirTemp("", "radar-cursor-")
		if err != nil {
			return nil, nil, fmt.Errorf("ai: cursor workdir: %w", err)
		}
		workdir = dir
		cleanup = func() { _ = os.RemoveAll(dir) }
	}
	server := cursorRunServer(s)
	if err := writeCursorMCPConfig(workdir, server, s.mcpURL); err != nil {
		cleanup()
		return nil, nil, err
	}

	// Only a CLI with permission rules lists every flag it takes, so only its
	// --help decides these spellings; any other CLI gets --workspace and
	// --approve-mcps.
	modern := cursorHelpSafeguards(help)
	workspaceFlag := "--workspace"
	if modern && !cursorHelpHasFlag(help, "--workspace") && cursorHelpHasFlag(help, "--cwd") {
		workspaceFlag = "--cwd"
	}
	args := []string{
		"-p", "--output-format", "stream-json",
		workspaceFlag, workdir,
		"--sandbox", "enabled", // request Cursor's sandbox; full-local consent does not treat it as a security boundary
	}
	if !modern || cursorHelpHasFlag(help, "--approve-mcps") {
		args = append(args, "--approve-mcps") // auto-approve the radar server for this headless run
	}
	if safeguarded {
		args = append(args, cursorSafeguardArgs(help, server, s.apply)...)
	} else {
		// Headless (-p) runs get no TTY, so nothing can answer Cursor's approval
		// prompts: without an approval flag the run aborts at the workspace-trust gate,
		// and the per-run throwaway workdir means a one-time manual trust never carries
		// over. The approve-everything flag is the load-bearing grant — it approves
		// tool calls, and on the CLIs that list --force it observably clears the
		// workspace gate as well (the force-only shim run pins that). --trust clears
		// only the gate: --approve-mcps registers the radar server but does NOT
		// approve its invocations, so a run granted trust alone has every MCP call
		// auto-denied and ends with no evidence.
		//
		// The grant also approves Cursor's built-in tools and every MCP server it
		// loaded, the user's own from ~/.cursor/mcp.json included. The versioned
		// full-local consent gate discloses that wider grant.
		args = append(args, approvalArgs...)
	}
	if s.model != "" {
		args = append(args, "--model", s.model) // free-form Cursor model slug; "" = the user's default
	}
	if s.sessionID != "" {
		args = append(args, "--resume", s.sessionID)
	}
	args = append(args, prompt)

	cmd := exec.CommandContext(ctx, a.bin, args...)
	cmd.Dir = workdir
	// Inherit the full environment in both profiles: Cursor's auth lives under its
	// home folder (and CURSOR_API_KEY), so a scrubbed env would break login. A
	// safeguarded run has no tool that can read it.
	//
	// Cursor shortens the MCP result it reports past its own size cap. A shortened
	// result no longer matches what Radar produced, so it cannot be cited. The cap
	// is raised to cover any result Radar retains.
	cmd.Env = append(os.Environ(), cursorResultCapEnv)
	if safeguarded {
		// The user's own settings can put the session in Cursor's auto-review mode,
		// where a classifier approves calls the rules never named.
		cmd.Env = append(cmd.Env, "GROK_AUTO_PERMISSION_MODE=0")
	}
	return cmd, cleanup, nil
}

var cursorResultCapEnv = "GROK_MAX_MCP_OUTPUT_BYTES=" + strconv.Itoa(utf8.UTFMax*maxToolPayload+1024)

// cursorMCPServer is the name Radar's MCP server has in the workspace config, and
// so the prefix of every Radar tool as Cursor names it.
const cursorMCPServer = "radar"

// cursorRunServer is the server name for one run's turns. Cursor merges MCP
// servers from the user's own Cursor and Claude settings, and those win a name
// clash. A safeguarded run's allow rules name the server, so it gets a name of
// its own: a "radar" the user registered stays denied. The name comes from the
// run's workspace, so a resumed session finds its tools under the same name.
func cursorRunServer(s turnSpec) string {
	if s.profile != ExecutionProfileSafeguarded {
		return cursorMCPServer
	}
	seed := s.workdir
	if seed == "" {
		seed = s.mcpURL
	}
	sum := sha256.Sum256([]byte(seed))
	return cursorMCPServer + hex.EncodeToString(sum[:6])
}

// cursorSafeguardArgs limits a run to Radar's own MCP tools. Three layers, since
// the user's Cursor and Claude settings still load:
//   - dontAsk refuses every call no rule allows, and the only allow rules name
//     Radar's tools for this kind of turn;
//   - --tools keeps one inert built-in, which drops the shell, file, web and
//     subagent tools; the MCP meta-tools stay. A list naming no tool the CLI has
//     keeps them all, with only a warning, so the built-ins are denied by rule too;
//   - deny rules cover the built-ins and every MCP tool outside Radar's server.
//     Deny outranks allow, so an allow rule in the user's own settings cannot
//     reopen either.
func cursorSafeguardArgs(help, server string, apply bool) []string {
	args := []string{
		"--trust", // the workspace MCP config loads only from a trusted folder
		"--permission-mode", "dontAsk",
		"--tools", "todo_write",
	}
	if cursorHelpHasFlag(help, "--no-memory") {
		args = append(args, "--no-memory") // cluster data stays out of the user's cross-session memory
	}
	tools := investigation.ReadOnlyTools
	if apply {
		tools = append(slices.Clone(tools), investigation.WriteTools...)
	}
	for _, t := range tools {
		args = append(args, "--allow", "MCPTool("+server+"__"+t+")")
	}
	for _, rule := range []string{"Bash", "Read", "Edit", "Write", "Grep", "Glob", "WebFetch", "WebSearch", "Agent"} {
		args = append(args, "--deny", rule)
	}
	for _, rule := range cursorDenyOtherMCPRules(server + "__") {
		args = append(args, "--deny", rule)
	}
	return args
}

// cursorDenyOtherMCPRules returns deny rules matching every MCP tool whose full
// name does not start with prefix. Cursor's rules are globs with no negation, so
// the complement is one rule per position: any name that differs from the prefix
// at that position.
func cursorDenyOtherMCPRules(prefix string) []string {
	rules := make([]string, 0, len(prefix))
	for i := 0; i < len(prefix); i++ {
		rules = append(rules, fmt.Sprintf("MCPTool(%s[!%c]*)", prefix[:i], prefix[i]))
	}
	return rules
}

// resolveApprovalFlags returns every approval flag this cursor-agent supports,
// from its --help. Errors if the probe is inconclusive or the CLI offers no
// known flag.
func (a *cursorAgent) resolveApprovalFlags() ([]string, error) {
	a.approvalMu.Lock()
	defer a.approvalMu.Unlock()
	if !a.approvalKnown {
		help, err := cursorHelpText(a.bin)
		if err != nil {
			a.help = ""
			return nil, err
		}
		a.help = help
		a.approvalArgs = cursorHelpApprovalFlags(help)
	}
	if !hasCursorForceGrant(a.approvalArgs) {
		return nil, errNoCursorApprovalFlag
	}
	return a.approvalArgs, nil
}

type cursorHelpEntry struct {
	modTime time.Time
	size    int64
	help    string
	err     error
	failed  time.Time
}

// cursorHelpRetry is how long a failed probe is remembered. Listing agents asks
// several times per request, and each ask of a hanging CLI waits out the probe.
const cursorHelpRetry = 30 * time.Second

var (
	cursorHelpMu    sync.Mutex
	cursorHelpCache = map[string]cursorHelpEntry{}
)

// cursorHelpText returns bin's --help output, run once per installed build: the
// entry is dropped when the file's size or modification time changes, so a CLI
// upgraded while Radar runs is probed again. A failure is kept only briefly.
func cursorHelpText(bin string) (string, error) {
	cursorHelpMu.Lock()
	defer cursorHelpMu.Unlock()
	info, statErr := os.Stat(bin)
	if statErr == nil {
		if e, ok := cursorHelpCache[bin]; ok && e.size == info.Size() && e.modTime.Equal(info.ModTime()) &&
			(e.err == nil || time.Since(e.failed) < cursorHelpRetry) {
			return e.help, e.err
		}
	}
	help, err := probeCursorHelp(bin)
	if statErr == nil {
		cursorHelpCache[bin] = cursorHelpEntry{modTime: info.ModTime(), size: info.Size(), help: help, err: err, failed: time.Now()}
	}
	return help, err
}

func probeCursorHelp(bin string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	help := exec.CommandContext(ctx, bin, "--help")
	help.Dir = launchDir()
	desktopenv.HideConsoleWindow(help)
	addAgentDirToPath(help)
	out, runErr := help.CombinedOutput()
	if ctx.Err() != nil {
		return "", fmt.Errorf("ai: Cursor Agent capability probe timed out")
	}
	if runErr != nil {
		// Whatever a failing launcher printed is not its flag list.
		return "", fmt.Errorf("ai: Cursor Agent capability probe failed: %w", runErr)
	}
	if len(bytes.TrimSpace(out)) == 0 {
		return "", fmt.Errorf("ai: Cursor Agent capability probe returned no help output")
	}
	log.Printf("[ai] cursor-agent approval flags=%v safeguards=%v", cursorHelpApprovalFlags(string(out)), cursorHelpSafeguards(string(out)))
	return string(out), nil
}

// probedHelp is the --help text the last resolveApprovalFlags call read, "" when
// it could not.
func (a *cursorAgent) probedHelp() string {
	a.approvalMu.Lock()
	defer a.approvalMu.Unlock()
	return a.help
}

// hasCursorForceGrant reports whether the resolved set carries the tool-approval
// grant. --trust alone is not enough: it clears the workspace gate, so the run
// starts and looks healthy, then auto-denies every MCP call and ends with no
// evidence. Failing here costs nothing; spawning burns a full agent turn.
func hasCursorForceGrant(flags []string) bool {
	return slices.Contains(flags, "--always-approve") || slices.Contains(flags, "--force") || slices.Contains(flags, "--yolo")
}

var errNoCursorApprovalFlag = fmt.Errorf("ai: installed cursor-agent supports no tool-approval flag (--always-approve/--force/--yolo); upgrade cursor-agent")

var errNoCursorSafeguards = fmt.Errorf("ai: installed cursor-agent has no permission rules, so Radar cannot limit it to Radar's tools; upgrade cursor-agent or use the full-local profile")

var (
	cursorTrustFlag = regexp.MustCompile(`(?m)^[[:space:]]*(-[[:alnum:]],?[[:space:]]+)?--trust([[:space:],=]|$)`)
	cursorForceFlag = regexp.MustCompile(`(?m)^[[:space:]]*(-[[:alnum:]],?[[:space:]]+)?--force([[:space:],=]|$)`)
	cursorYoloFlag  = regexp.MustCompile(`(?m)^[[:space:]]*(-[[:alnum:]],?[[:space:]]+)?--yolo([[:space:],=]|$)`)
)

// cursorHelpHasFlag reports whether --help lists flag as an option of its own.
func cursorHelpHasFlag(help, flag string) bool {
	re, err := regexp.Compile(`(?m)^[[:space:]]*(-[[:alnum:]],?[[:space:]]+)?` + regexp.QuoteMeta(flag) + `([[:space:],=]|$)`)
	return err == nil && re.MatchString(help)
}

// cursorHelpSafeguards reports whether this CLI has what a safeguarded run is
// built from: a permission mode that refuses unlisted calls, allow and deny
// rules, and a built-in tool allowlist.
func cursorHelpSafeguards(help string) bool {
	for _, flag := range []string{"--permission-mode", "--allow", "--deny", "--tools"} {
		if !cursorHelpHasFlag(help, flag) {
			return false
		}
	}
	return true
}

// cursorHelpApprovalFlags returns the supported approval flags, empty if none.
// --always-approve, --force and --yolo name the same grant, so only one is taken,
// in that order of preference. A CLI with permission rules takes --trust without
// listing it, and loads the workspace MCP config only from a trusted folder.
func cursorHelpApprovalFlags(help string) []string {
	var flags []string
	switch {
	case cursorHelpHasFlag(help, "--always-approve"):
		flags = append(flags, "--always-approve")
	case cursorForceFlag.MatchString(help):
		flags = append(flags, "--force")
	case cursorYoloFlag.MatchString(help):
		flags = append(flags, "--yolo")
	}
	if cursorTrustFlag.MatchString(help) || cursorHelpSafeguards(help) {
		flags = append(flags, "--trust")
	}
	return flags
}

// writeCursorMCPConfig points Cursor at radar's MCP via the workspace-local config
// (<workdir>/.cursor/mcp.json). The endpoint is loopback-only in standalone mode,
// so no auth header.
func writeCursorMCPConfig(workdir, server, mcpURL string) error {
	dir := filepath.Join(workdir, ".cursor")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("ai: cursor mcp config dir: %w", err)
	}
	cfg := map[string]any{"mcpServers": map[string]any{server: map[string]any{"url": mcpURL}}}
	b, err := json.Marshal(cfg)
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, "mcp.json"), b, 0o600)
}

// Cursor stream-json event shapes (`cursor-agent -p --output-format stream-json`).
// Only the fields we consume. session_id rides on every event.
type cursorEvent struct {
	Type      string          `json:"type"`    // system|user|assistant|thinking|tool_call|result
	Subtype   string          `json:"subtype"` // init | delta | started | completed | success | ...
	SessionID string          `json:"session_id"`
	CallID    string          `json:"call_id"` // on tool_call, in the function-call shape
	Model     string          `json:"model"`   // on system/init
	Text      string          `json:"text"`    // on thinking/delta
	Message   *cursorMessage  `json:"message"` // on assistant/user
	ToolCall  *cursorToolCall `json:"tool_call"`
	Result    string          `json:"result"`   // on result: full concatenated answer text
	IsError   bool            `json:"is_error"` // on result: the turn failed (don't treat result as a verdict)
}

type cursorMessage struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// cursorToolCall carries one of several sub-objects keyed by tool kind
// (mcpToolCall, listMcpResourcesToolCall, shell, …). We only surface the
// cluster-touching calls: mcpToolCall, or a function call to the MCP meta-tool on
// a CLI that reports every tool as a function. toolCallId (the event's call_id in
// the function shape) correlates started↔completed.
type cursorToolCall struct {
	ToolCallID  string              `json:"toolCallId"`
	MCPToolCall *cursorMCPCall      `json:"mcpToolCall"`
	Function    *cursorFunctionCall `json:"function"`
}

// cursorFunctionCall is the function-call shape: name is the built-in tool, and
// for the MCP meta-tool the arguments name the server's tool and carry its input.
type cursorFunctionCall struct {
	Name      string                `json:"name"`
	Arguments string                `json:"arguments"` // JSON text
	Result    *cursorFunctionResult `json:"result"`
}

type cursorFunctionResult struct {
	Success *struct {
		Output json.RawMessage `json:"output"`
	} `json:"success"`
	Error []struct {
		Content struct {
			Text string `json:"text"`
		} `json:"content"`
	} `json:"error"`
}

// cursorMCPMetaTool is the built-in through which that CLI calls MCP tools.
const cursorMCPMetaTool = "use_tool"

type cursorMCPCall struct {
	Args struct {
		ToolName string          `json:"toolName"`
		Args     json.RawMessage `json:"args"`
	} `json:"args"`
	Result *cursorMCPResult `json:"result"`
}

// cursorMCPResult mirrors the McpResult protobuf oneof emitted by Cursor
// 2026.08.25. The CLI JSON projection uses lowerCamelCase field names.
type cursorMCPResult struct {
	Success          *cursorMCPSuccess          `json:"success"`
	Error            *cursorMCPError            `json:"error"`
	Rejected         *cursorMCPRejected         `json:"rejected"`
	PermissionDenied *cursorMCPPermissionDenied `json:"permissionDenied"`
	ToolNotFound     *cursorMCPToolNotFound     `json:"toolNotFound"`
	ServerNotFound   *cursorMCPServerNotFound   `json:"serverNotFound"`
	Approved         *struct{}                  `json:"approved"`
}

type cursorMCPSuccess struct {
	IsError bool `json:"isError"`
	Content []struct {
		Text struct {
			Text string `json:"text"`
		} `json:"text"`
	} `json:"content"`
}

type cursorMCPError struct {
	Error string `json:"error"`
}

type cursorMCPRejected struct {
	Reason     string `json:"reason"`
	IsReadonly bool   `json:"isReadonly"`
}

type cursorMCPPermissionDenied struct {
	Error      string `json:"error"`
	IsReadonly bool   `json:"isReadonly"`
}

type cursorMCPToolNotFound struct {
	Name           string   `json:"name"`
	AvailableTools []string `json:"availableTools"`
}

type cursorMCPServerNotFound struct {
	Name             string   `json:"name"`
	AvailableServers []string `json:"availableServers"`
}

func (a *cursorAgent) parseStream(r io.Reader, onEvent func(StreamEvent)) Diagnosis {
	return parseCursorStream(cursorMCPServer, r, onEvent)
}

func (a *cursorAgent) parseTurnStream(s turnSpec, r io.Reader, onEvent func(StreamEvent)) Diagnosis {
	return parseCursorStream(cursorRunServer(s), r, onEvent)
}

// parseCursorStream reads one turn's output. Only calls to server, the name
// Radar's MCP server has in this turn, are the investigation's steps.
func parseCursorStream(server string, r io.Reader, onEvent func(StreamEvent)) Diagnosis {
	var refusal string
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4<<20)
	var sessionID string
	var answer strings.Builder // streamed assistant text (fallback)
	var finalText string       // authoritative full answer from the result event

	for sc.Scan() {
		line := bytes.TrimSpace(sc.Bytes())
		if len(line) == 0 || line[0] != '{' {
			continue
		}
		var e cursorEvent
		if json.Unmarshal(line, &e) != nil {
			continue
		}
		if e.SessionID != "" {
			sessionID = e.SessionID
		}
		switch e.Type {
		case "system":
			// Cursor's init names the model but not its MCP servers or tools.
			if e.Subtype == "init" {
				onEvent(StreamEvent{Type: "phase", Phase: "ready", Model: e.Model})
			}
		case "thinking":
			if e.Subtype == "delta" && e.Text != "" {
				onEvent(StreamEvent{Type: "thinking", Token: e.Text})
			}
		case "assistant":
			if e.Message != nil {
				for _, c := range e.Message.Content {
					if c.Type == "text" {
						answer.WriteString(c.Text)
					}
				}
			}
		case "tool_call":
			if text := cursorToolCallEvent(e, server, onEvent); refusal == "" {
				refusal = text
			}
		case "result":
			// On a failed turn, don't promote the result string to the verdict — it's
			// an error message, not a diagnosis. Leaving finalText empty degrades to
			// the streamed assistant text (or an inconclusive verdict), and the
			// generic runner surfaces the failure via the CLI's nonzero exit.
			if e.Result != "" && !e.IsError {
				finalText = e.Result
			}
		}
	}

	text := finalText
	if text == "" {
		text = answer.String()
	}
	d := diagnosisFromText(text)
	d.SessionID = sessionID
	// Cursor exits zero after refusing a call. With no verdict, the refusal is
	// why, and the runner reports it.
	d.cliErrText = refusal
	return d
}

// cursorToolCallEvent surfaces an MCP tool call as a running/done step. Non-MCP
// tool calls (resource discovery, shell) are not surfaced — they aren't part of
// the investigation transcript the user cares about. It returns the text of a
// Radar call that Cursor refused for want of approval.
func cursorToolCallEvent(e cursorEvent, server string, onEvent func(StreamEvent)) string {
	tc := e.ToolCall
	if tc == nil {
		return ""
	}
	if tc.MCPToolCall == nil {
		return cursorFunctionCallEvent(e, server, onEvent)
	}
	m := tc.MCPToolCall
	switch e.Subtype {
	case "started":
		onEvent(StreamEvent{Type: "step", Step: &StepInfo{
			ID: tc.ToolCallID, Tool: m.Args.ToolName, Status: "running",
			Summary: toolArgsText(m.Args.Args),
		}})
	case "completed":
		resultText, evidenceRef := investigation.SplitRefMarker(
			cursorMCPResultText(m),
		)
		res, trunc := capPayload(resultText)
		onEvent(StreamEvent{Type: "step", Step: &StepInfo{
			ID: tc.ToolCallID, Tool: m.Args.ToolName, Status: "done",
			Result: res, EvidenceRef: evidenceRef,
			IsError: cursorMCPResultErrorState(m.Result), Truncated: trunc,
			producerResult: &resultText,
		}})
	}
	return ""
}

// cursorFunctionCallEvent surfaces a Radar MCP call reported in the function-call
// shape. Calls to other servers and to other built-ins are not surfaced.
func cursorFunctionCallEvent(e cursorEvent, server string, onEvent func(StreamEvent)) (refusal string) {
	fn := e.ToolCall.Function
	if fn == nil || fn.Name != cursorMCPMetaTool {
		return ""
	}
	var call struct {
		ToolName  string          `json:"tool_name"`
		ToolInput json.RawMessage `json:"tool_input"`
	}
	if json.Unmarshal([]byte(fn.Arguments), &call) != nil {
		return ""
	}
	tool, ok := strings.CutPrefix(call.ToolName, server+"__")
	if !ok {
		return ""
	}
	switch e.Subtype {
	case "started":
		onEvent(StreamEvent{Type: "step", Step: &StepInfo{
			ID: e.CallID, Tool: tool, Status: "running",
			Summary: toolArgsText(call.ToolInput),
		}})
	case "completed":
		text, isError := cursorFunctionResultText(fn.Result)
		resultText, evidenceRef := investigation.SplitRefMarker(text)
		res, trunc := capPayload(resultText)
		onEvent(StreamEvent{Type: "step", Step: &StepInfo{
			ID: e.CallID, Tool: tool, Status: "done",
			Result: res, EvidenceRef: evidenceRef,
			IsError: isError, Truncated: trunc,
			producerResult: &resultText,
		}})
		if isError != nil && *isError && cursorApprovalRefused(text) {
			return text
		}
	}
	return ""
}

// cursorFunctionResultText returns a function-call result's text and whether the
// call failed; nil when the result does not say. A refused or denied call arrives
// as an error, like a failed one.
func cursorFunctionResultText(result *cursorFunctionResult) (string, *bool) {
	if result == nil {
		return "", nil
	}
	failed := true
	if len(result.Error) > 0 {
		var b strings.Builder
		for _, part := range result.Error {
			b.WriteString(part.Content.Text)
		}
		return b.String(), &failed
	}
	if result.Success == nil {
		return "", nil
	}
	var output struct {
		OkayOutput *string
	}
	if json.Unmarshal(result.Success.Output, &output) == nil && output.OkayOutput != nil {
		failed = false
		return *output.OkayOutput, &failed
	}
	return string(result.Success.Output), nil
}

func cursorMCPResultErrorState(result *cursorMCPResult) *bool {
	if result == nil {
		return nil
	}
	confirmed := false
	switch {
	case result.Success != nil:
		confirmed = result.Success.IsError
	case result.Approved != nil:
		confirmed = false
	case result.Error != nil,
		result.Rejected != nil,
		result.PermissionDenied != nil,
		result.ToolNotFound != nil,
		result.ServerNotFound != nil:
		confirmed = true
	default:
		return nil
	}
	return &confirmed
}

// cursorMCPResultText joins the text parts of a Cursor mcpToolCall result. Cursor
// nests the text one level deeper than Codex: content[].text.text. Capping happens
// at the call site so the truncated flag can be surfaced.
func cursorMCPResultText(m *cursorMCPCall) string {
	if m.Result == nil {
		return ""
	}
	result := m.Result
	switch {
	case result.Success != nil:
		var b strings.Builder
		for _, c := range result.Success.Content {
			b.WriteString(c.Text.Text)
		}
		if b.Len() == 0 && result.Success.IsError {
			return "Cursor reported an MCP tool error without details."
		}
		return b.String()
	case result.Error != nil:
		return cursorMCPFailureText("Cursor reported an MCP tool error", result.Error.Error)
	case result.Rejected != nil:
		return cursorMCPAccessFailureText("Cursor rejected the MCP tool call", result.Rejected.Reason, result.Rejected.IsReadonly)
	case result.PermissionDenied != nil:
		return cursorMCPAccessFailureText("Cursor denied permission for the MCP tool call", result.PermissionDenied.Error, result.PermissionDenied.IsReadonly)
	case result.ToolNotFound != nil:
		text := "Cursor could not find the requested MCP tool"
		if result.ToolNotFound.Name != "" {
			text = fmt.Sprintf("Cursor could not find MCP tool %q", result.ToolNotFound.Name)
		}
		if len(result.ToolNotFound.AvailableTools) > 0 {
			text += "; available tools: " + strings.Join(result.ToolNotFound.AvailableTools, ", ")
		}
		return text
	case result.ServerNotFound != nil:
		text := "Cursor could not find the requested MCP server"
		if result.ServerNotFound.Name != "" {
			text = fmt.Sprintf("Cursor could not find MCP server %q", result.ServerNotFound.Name)
		}
		if len(result.ServerNotFound.AvailableServers) > 0 {
			text += "; available servers: " + strings.Join(result.ServerNotFound.AvailableServers, ", ")
		}
		return text
	case result.Approved != nil:
		return "Cursor approved the MCP tool call."
	default:
		return ""
	}
}

func cursorMCPFailureText(summary, detail string) string {
	if detail == "" {
		return summary + " without details."
	}
	return summary + ": " + detail
}

func cursorMCPAccessFailureText(summary, detail string, isReadonly bool) string {
	text := cursorMCPFailureText(summary, detail)
	if isReadonly {
		text += " (read-only tool)"
	}
	return text
}
