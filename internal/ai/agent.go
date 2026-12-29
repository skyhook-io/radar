package ai

import (
	"context"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
)

// Agent abstracts a coding CLI Radar drives for AI investigations. Each backend knows
// how to spawn its CLI for one turn (flags, MCP wiring, env, cwd) and how to parse
// that CLI's event stream into radar's normalized StreamEvents + final Diagnosis.
// The generic run loop (process group, stdout pipe, lifecycle) lives in Diagnoser.
type Agent interface {
	// Name is the stable backend identifier ("claude", "codex").
	Name() string
	// Path is the resolved executable this backend actually drives.
	Path() string
	// SigninCmd is shown when the CLI reports that it is signed out.
	SigninCmd() string
	// command builds the fully-configured *exec.Cmd for one turn (bin, args, env,
	// cwd) plus a cleanup for any temp files it created.
	command(ctx context.Context, s turnSpec) (*exec.Cmd, func(), error)
	// parseStream consumes the CLI's stdout, emits normalized events, and returns
	// the assembled Diagnosis (including the resumable session id).
	parseStream(r io.Reader, onEvent func(StreamEvent)) Diagnosis
}

// turnStreamParser is for a backend whose output can only be read knowing the
// turn that produced it.
type turnStreamParser interface {
	parseTurnStream(s turnSpec, r io.Reader, onEvent func(StreamEvent)) Diagnosis
}

// ExecutionProfile describes how Radar starts a local agent. It is a product
// contract, not a claim about a particular CLI flag: safeguarded is available
// only when Radar can enforce the restrictions for that agent.
type ExecutionProfile string

const (
	ExecutionProfileSafeguarded ExecutionProfile = "safeguarded"
	ExecutionProfileFullLocal   ExecutionProfile = "full-local"
)

// turnSpec is everything an Agent needs to build one turn, independent of CLI.
type turnSpec struct {
	mcpURL       string // radar MCP endpoint (read-only or full) to point the agent at
	prompt       string // the user/turn prompt
	systemPrompt string // SRE+security framing; set only on the first turn (empty on resume)
	sessionID    string // resume target; empty means a fresh session
	apply        bool   // user-confirmed remediation turn (write tools allowed)
	profile      ExecutionProfile
	model        string // optional model override; empty = the CLI's default
	effort       string // optional reasoning effort (Codex only); empty = default
	maxTurns     int
	// workdir is a stable per-RUN scratch directory (same across the run's turns).
	// Cursor needs it: its --resume is workspace-scoped, so follow-ups must run in
	// the same workspace as the first turn. Empty for one-shot (non-RunManager) use.
	workdir string
}

// resolveAgent picks a backend from the CLI binary name (e.g. RADAR_AI_CLI_BIN or
// the detected CLI): Cursor, Codex, OpenCode, or Claude by default.
func resolveAgent(bin string) Agent {
	base := strings.ToLower(filepath.Base(bin))
	switch {
	case strings.Contains(base, "cursor"):
		return &cursorAgent{bin: bin}
	case strings.Contains(base, "codex"):
		return &codexAgent{bin: bin}
	case strings.TrimSuffix(base, filepath.Ext(base)) == "opencode" || strings.HasPrefix(base, "opencode-"):
		return &opencodeAgent{bin: bin}
	default:
		return &claudeAgent{bin: bin}
	}
}
