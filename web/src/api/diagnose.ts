// Client for local AI investigations (OSS BYO-agent). The agent CLI runs
// on the user's own machine/subscription against Radar's MCP; this just starts
// the investigation and consumes its SSE event stream.
import { getApiBase, getAuthHeaders, getCredentialsMode } from "./config";
import { connectionHeaderValue, connectionHeaders } from "./connectionBinding";

export interface AgentInfo {
  name: string;
  label: string;
  path: string;
  version: string;
  present: boolean;
  supported: boolean;
  profiles?: ExecutionProfile[];
  consentSurfaces?: Partial<Record<ExecutionProfile, string>>;
  hosted?: boolean;
  /** Hosted backends opt in only when they implement assessment-bound, tool-free explanations. */
  assessmentExplanations?: boolean;
  /** The backend performs a user-confirmed Apply turn. Absent means read-only. */
  apply?: boolean;
  /** The backend re-checks the resource after an Apply. Absent means it does not. */
  verification?: boolean;
  /** The backend opens a run from a question, with or without a resource.
   *  Also enables resource-pinned questions. */
  questions?: boolean;
  /** The backend accepts an opening question about one selected resource. */
  targetQuestions?: boolean;
}

export interface AgentsResponse {
  agents: AgentInfo[];
  enabled: boolean;
  // eligible: this run mode supports local BYO-agent investigations (no proxy/OIDC
  // auth, investigation MCP mounted) - true even when no agent is installed. Lets the UI tell
  // "install an agent to enable this" (eligible && !enabled) apart from "not
  // available here" (auth/cloud/--no-mcp). Absent on older servers / embed hosts.
  eligible?: boolean;
  // Why investigations can't run here when not eligible: "shared" for a team
  // installation (auth or operator-managed config), "no-mcp" when the MCP
  // mount is off. Empty when eligible; absent on older servers.
  unavailableReason?: "" | "shared" | "no-mcp";
  // cliOverride: RADAR_AI_CLI_BIN is set, pinning the engine to one CLI. With
  // CLIs detected and investigations still off, that variable is what's broken.
  // Absent on older servers and embed hosts.
  cliOverride?: boolean;
  // Machine-scoped consent per disclosure surface, recorded server-side
  // (~/.radar) — one acknowledgment covers the web panel and the CLI.
  consented?: Record<string, boolean>;
  // Process-wide RADAR_AI_TURN_TIMEOUT default in seconds. Absent on older
  // servers, which also ignore the per-run override in createRun.
  turnTimeoutSeconds?: number;
}

// Per-run overrides are deliberately bounded; the operator's environment
// default is not. The server applies the same limits.
export const MIN_TURN_TIMEOUT_MINUTES = 1;
export const MAX_TURN_TIMEOUT_MINUTES = 1440;
export const MIN_TURN_TIMEOUT_SECONDS = MIN_TURN_TIMEOUT_MINUTES * 60;
export const MAX_TURN_TIMEOUT_SECONDS = MAX_TURN_TIMEOUT_MINUTES * 60;

/** Empty means use the server default; otherwise whole minutes in range. */
export function parseTurnTimeoutMinutes(value: string): {
  seconds: number | null;
  error?: string;
} {
  const trimmed = value.trim();
  if (trimmed === "") return { seconds: null };
  if (!/^\d+$/.test(trimmed)) {
    return { seconds: null, error: "Enter a whole number of minutes." };
  }
  const minutes = Number(trimmed);
  if (
    !Number.isSafeInteger(minutes) ||
    minutes < MIN_TURN_TIMEOUT_MINUTES ||
    minutes > MAX_TURN_TIMEOUT_MINUTES
  ) {
    return {
      seconds: null,
      error: "Use 1 to 1440 minutes (up to 24 hours).",
    };
  }
  return { seconds: minutes * 60 };
}

/** Human-readable default for the Settings hint (for example, 45m or 90s). */
export function formatTurnTimeout(seconds?: number | null): string {
  if (!seconds || seconds <= 0) return "";
  return seconds % 60 === 0 ? `${seconds / 60}m` : `${seconds}s`;
}

export type ExecutionProfile = "safeguarded" | "full-local";

export interface DiagnoseStep {
  id: string;
  tool: string;
  status: "running" | "done";
  ms?: number;
  summary?: string; // input args (on running)
  result?: string; // result text (on done), capped
  evidenceRef?: string; // server-issued reference used to bind a root cause to this exact result
  // Server validated Radar's uncapped producer result and this retained result
  // as its exact capped derivative.
  radarEvidence?: boolean;
  isError?: boolean; // authoritative agent-host result; absent means unknown
  truncated?: boolean; // result was capped — payload shown/copied is partial
}

export interface RootCauseEvidence {
  status: "linked" | "missing" | "invalid";
  refs?: string[];
}

/**
 * How the agent frames one cited Radar result. Roles order cards; they never
 * hide one.
 *
 * One half of a Go↔TS contract: `Roles` in pkg/investigation/verdict.go and
 * EVIDENCE_ROLES in components/diagnose/investigationCase.ts must list exactly
 * these roles. Change all three together.
 */
export type DiagnosisEvidenceRole =
  "cause" | "symptom" | "context" | "benign" | "demoted" | "rules_out";

/**
 * Which observation inside one tool result a claim is about. Agent text
 * copied verbatim by the server; the UI resolves it against captured evidence
 * and places the claim only on an exact, unique match.
 */
export interface DiagnosisEvidenceSubject {
  group?: string;
  kind: string;
  namespace?: string;
  /** Absent when the subject is a listing cited for what it does not contain. */
  name?: string;
  container?: string;
  stream?: "current" | "previous";
  /** Evidence kind (resource, logs, events, changes, metrics, …). */
  observation?: string;
}

/** One server-bound item of the agent's case. Unlinked items are never rendered. */
export interface DiagnosisEvidenceItem {
  status: "linked" | "unlinked";
  ref?: string;
  role?: DiagnosisEvidenceRole;
  claim?: string;
  /** The agent's own statement of what this result does not cover. */
  gap?: string;
  subject?: DiagnosisEvidenceSubject;
}

export interface DiagnosisRuledOut {
  hypothesis: string;
  /** Index into Diagnosis.evidence of the item whose result contradicted it. */
  evidenceIndex: number;
}

export type DiagnosisCertainty = "established" | "likely" | "suspected";
export type DiagnosisStepKind = "mitigate" | "verify" | "investigate";

/** One typed next step; `remediation` mirrors `steps[].text` when steps are present. */
export interface DiagnosisStep {
  text: string;
  kind: DiagnosisStepKind;
  /** The condition under which this step is the right one, when the agent named one. */
  precondition?: string;
}

export interface Diagnosis {
  healthy?: boolean;
  inconclusive?: boolean; // investigated but couldn't determine — distinct from healthy
  rootCause: string;
  /**
   * The plain-language headline; `rootCause` stays the technical one-liner.
   * Present only on turns from a backend that emits the story contract; its
   * absence selects the previous rendering.
   */
  summary?: string;
  /** The agent's own word for how sure it is; rendered in the agent tone, never as a Radar mark. */
  certainty?: DiagnosisCertainty;
  /** What would change the answer or could not be verified. Rendered above the story fold. */
  unresolved?: string[];
  /** A follow-up answer that replaces the assessment on screen (server-validated as a complete verdict). */
  revisesAssessment?: boolean;
  /** Typed next steps; absent on older runs, where `remediation` is the only list. */
  steps?: DiagnosisStep[];
  rootCauseEvidence?: RootCauseEvidence;
  /** The agent's case over Radar's evidence; absent from hosted backends and older runs. */
  evidence?: DiagnosisEvidenceItem[];
  /** How many of the agent's evidence entries never reached the UI, including ones cut before they got a slot in `evidence`. */
  unlinkedEvidence?: number;
  /** The agent's evidence field was not a list, so none of it could be read. */
  evidenceMalformed?: boolean;
  /** Valid next steps, open items and ruled-out hypotheses a count cap left out of this record. */
  omittedEntries?: number;
  ruledOut?: DiagnosisRuledOut[];
  report: string;
  /** The agent's evidence ledger, written before its verdict block; shown in Activity, never in Findings. */
  notes?: string;
  remediation: string[];
  recommendedIndex?: number; // 1-based index into remediation of the step Apply performs
  recommendedReason?: string; // why the recommended step is the safe pick
  confidence?: number;
  costUsd?: number;
  turns?: number;
  sessionId?: string;
}

export interface HealthLine {
  severity?: string;
  reason?: string; // issue Reason / audit CheckID
  message?: string;
}

export interface ResourceHealthSignal {
  health?: string;
  issueCount?: number;
  highestSeverity?: string;
  topReason?: string;
  issues?: HealthLine[];
  auditCount?: number;
  auditSeverity?: string;
  topFinding?: string;
  auditFindings?: HealthLine[];
}

export type ApplyMutationOutcome = "confirmed" | "failed" | "unknown";

// One MCP server's connection state as the agent CLI reported it at startup.
// Only "connected" means its tools are usable.
export interface MCPServerStatus {
  name: string;
  status: string;
}

export interface DiagnoseStreamEvent {
  /** Server time of the saved event, or current server time at the replay boundary. */
  recordedAt?: string;
  type:
    | "turn"
    | "phase"
    | "step"
    | "thinking"
    | "done"
    | "error"
    | "closed"
    | "history_unavailable"
    | "replay_complete";
  phase?: string; // "investigating" | "connected" | "ready"
  // Startup facts the agent CLI reported on the "ready" phase.
  model?: string;
  toolCount?: number; // Radar tools the agent registered
  mcpServers?: MCPServerStatus[];
  step?: DiagnoseStep;
  token?: string;
  diagnosis?: Diagnosis;
  error?: string;
  question?: string; // on "turn"
  apply?: boolean; // on "turn"
  verify?: boolean; // on "turn": explicit post-change re-check
  explainAssessment?: number; // on "turn": originating assessment done-event sequence
  // Evidence-backed mutation truth on an apply turn's terminal event. Only
  // "confirmed" means a Radar write tool authoritatively reported success.
  applyOutcome?: ApplyMutationOutcome;
  // On an apply terminal event, the server durably queued the adjacent
  // read-only verification turn. This prevents an idle control flash between
  // the two SSE events without inferring lifecycle from copy.
  verificationScheduled?: boolean;
  retryable?: boolean; // on "history_unavailable": keep native EventSource reconnect alive
  actor?: string; // human author on shared hosted transcripts
}

// A run is a durable, server-owned investigation. Its lifetime is independent of
// any browser tab — it survives panel close / navigation / refresh while the radar
// server runs.
export interface RunSummary {
  id: string;
  /** Stored target Kind; existing hosted runs may contain a plural API resource name. */
  kind: string;
  /** Kubernetes API group; empty means the core API group. */
  group: string;
  namespace: string;
  name: string;
  /** The original issue, when the backend verified one at admission. */
  issueId?: string;
  context: string;
  agent?: string; // backend CLI that drove this run ("claude"/"codex")
  profile?: ExecutionProfile;
  model?: string;
  effort?: string;
  managedBy?: string; // GitOps/Helm owner of the target ("Argo CD"/"Flux"/"Helm"), for the Apply warning
  health?: ResourceHealthSignal;
  /** The engineer's opening question, when the run started with one. A run
   *  with a question and an empty name has no resource. */
  question?: string;
  /** Where the question said to start looking; empty means the whole cluster. */
  namespaces?: string[];
  /** How far before the question the problem started: 15m, 1h, 6h or 24h. */
  lookBack?: string;
  /** When the question was first asked, when that was before this run
   *  started (a re-run or a narrowed run). */
  askedAt?: string;
  status: "running" | "stopping" | "done" | "error" | "stopped" | "stale";
  sessionId?: string;
  preview?: string;
  /** When the turn behind preview finished. Set only when preview is an
   *  assessment Findings shows; absent before any, or when the server
   *  doesn't record it. */
  assessedAt?: string;
  createdAt: string;
  updatedAt: string;
  visibility?: "private" | "organization";
  ownedByMe?: boolean;
  canManageVisibility?: boolean;
  canContinue?: boolean;
  /** Why a run with canContinue false can't take a follow-up, in words for
   *  the reader, when the host knows. Absent: a generic read-only notice. */
  continueBlockedReason?: string;
  trigger?: "interactive" | "background";
  radarUrl?: string;
}

export async function fetchAgents(
  signal?: AbortSignal,
): Promise<AgentsResponse> {
  const res = await fetch(`${getApiBase()}/agents`, {
    credentials: getCredentialsMode(),
    headers: getAuthHeaders(),
    signal,
  });
  if (!res.ok) throw new Error(`agents: ${res.status}`);
  const body = (await res.json()) as AgentsResponse & {
    agents: AgentInfo[] | null;
  };
  // Older Radar servers send "no agent found" as JSON null, not []. This client
  // also runs against servers of other versions, and that is the single most
  // common response on a machine with no CLI, so normalise here rather than in
  // every caller that reaches for .filter.
  return { ...body, agents: body.agents ?? [] };
}

/**
 * What an agent CLI's own status command says about its sign-in. "unknown"
 * covers agents Radar doesn't check, timeouts and unrecognized answers; only
 * "signed-out" is acted on.
 */
export interface AgentSigninStatus {
  agent: string;
  state: "signed-in" | "signed-out" | "unknown";
  /** The command that signs the agent in; set only when signed out. */
  signinCmd?: string;
}

// fetchAgentSignin asks the server to run the agent's status command for runs
// with this profile (cached briefly server-side). refresh discards that cache:
// the user's "check again".
export async function fetchAgentSignin(
  agent: string,
  profile: ExecutionProfile,
  refresh: boolean,
  signal?: AbortSignal,
): Promise<AgentSigninStatus> {
  const params = new URLSearchParams({ agent, profile });
  if (refresh) params.set("refresh", "1");
  const res = await fetch(`${getApiBase()}/agents/signin?${params}`, {
    credentials: getCredentialsMode(),
    headers: getAuthHeaders(),
    signal,
  });
  if (!res.ok) throw new Error(`agent sign-in: ${res.status}`);
  return res.json();
}

/**
 * Why a host refused an investigation, and what would unblock it. Hosts that
 * meter investigations send these beside the sentence to show, so an embedding
 * app can offer the matching action. Radar's own backend sends only
 * INVESTIGATIONS_AT_CAPACITY, with limit.
 */
export interface DiagnoseRefusal {
  /** Machine-readable code, e.g. "ai_quota_exhausted". */
  code?: string;
  reason?: string;
  action?: string;
  limit?: number;
  context?: string;
}

// The sentence to show is `detail` when a host sends one, else `error`. A
// host's machine-readable code is `code`, or `error` when that is not the
// sentence itself.
const connectionRefusals: Record<string, string> = {
  context_changed:
    "The cluster changed since this view loaded. Check which cluster you're on and ask again.",
  cluster_unavailable:
    "Radar isn't connected to a cluster right now. Ask again once it reconnects.",
};

async function diagnoseError(res: Response): Promise<DiagnoseError> {
  let body: Record<string, unknown> | null = null;
  try {
    const d: unknown = await res.json();
    if (d && typeof d === "object") body = d as Record<string, unknown>;
  } catch {
    /* ignore */
  }
  const str = (v: unknown) =>
    typeof v === "string" && v.trim() !== "" ? v : undefined;
  const detail = str(body?.detail);
  const error = str(body?.error);
  // The connection check refuses before Diagnose runs; its general wording is
  // about writes ("Nothing was changed"), which reads oddly for an investigation.
  const refusal = connectionRefusals[str(body?.error_code) ?? ""];
  const message = refusal ?? detail ?? error ?? `request failed (${res.status})`;
  return new DiagnoseError(res.status, message, {
    code: str(body?.code) ?? (detail && error !== detail ? error : undefined),
    reason: str(body?.reason),
    action: str(body?.action),
    limit:
      typeof body?.limit === "number" && body.limit > 0
        ? body.limit
        : undefined,
    context: str(body?.context),
  });
}

// DiagnoseError carries the HTTP status so callers can special-case (e.g. 409 cap).
export class DiagnoseError extends Error {
  status: number;
  code?: string;
  reason?: string;
  action?: string;
  /** With INVESTIGATIONS_AT_CAPACITY: how many investigations run at once,
   * and the cluster the start was refused in. */
  limit?: number;
  context?: string;
  constructor(status: number, message: string, refusal?: DiagnoseRefusal) {
    super(message);
    this.status = status;
    this.code = refusal?.code;
    this.reason = refusal?.reason;
    this.action = refusal?.action;
    this.limit = refusal?.limit;
    this.context = refusal?.context;
  }
}

/** Code Radar sends when every investigation slot is taken. */
export const INVESTIGATIONS_AT_CAPACITY = "investigations_at_capacity";

export interface InvestigationCapacity {
  /** How many investigations run at once. */
  limit: number;
  /** The cluster the start was refused in. */
  context?: string;
}

/** Set when error is Radar refusing a start because every investigation slot
 * is taken; otherwise null. */
export function investigationCapacity(
  error: unknown,
): InvestigationCapacity | null {
  if (
    !(error instanceof DiagnoseError) ||
    error.code !== INVESTIGATIONS_AT_CAPACITY ||
    !error.limit
  ) {
    return null;
  }
  return { limit: error.limit, context: error.context };
}

/** A host's refusal of an investigation request, with what would unblock it. */
export interface InvestigationRefusal {
  status: number;
  /** The sentence shown to the user. */
  message: string;
  code?: string;
  reason?: string;
  action?: string;
}

/** The refusal a DiagnoseError carries, or null when the host sent none.
 * Radar's own capacity code is not a host refusal: the UI recovers from it
 * itself (see investigationCapacity). */
export function investigationRefusal(
  error: unknown,
): InvestigationRefusal | null {
  if (!(error instanceof DiagnoseError)) return null;
  if (error.code === INVESTIGATIONS_AT_CAPACITY) return null;
  if (!error.code && !error.reason && !error.action) return null;
  return {
    status: error.status,
    message: error.message,
    code: error.code,
    reason: error.reason,
    action: error.action,
  };
}

const RUNS = () => `${getApiBase()}/diagnose/runs`;

/** A fresh observation of the specific issue associated with an investigation. */
export interface OriginalIssueObservation {
  status: 'active' | 'cleared' | 'unknown';
  reason: 'detected' | 'detected_again' | 'healthy_target' | 'unverified_origin' | 'incomplete_read' | 'unconfirmed_health' | 'recently_stable'
    | 'target_changed' | 'different_occurrence' | 'read_unavailable';
  checkedAt: string;
  category?: string;
  evidence?: string;
}

export async function getOriginalIssue(runId: string, signal: AbortSignal): Promise<OriginalIssueObservation> {
  const response = await fetch(`${RUNS()}/${encodeURIComponent(runId)}/original-issue`, {
    credentials: getCredentialsMode(),
    headers: { ...getAuthHeaders(), ...connectionHeaders(connectionHeaderValue()) },
    signal,
  });
  if (!response.ok) throw await diagnoseError(response);
  return response.json();
}

// createRun starts a server-side investigation (or focuses a live one for the same
// target) and returns its run summary.
export async function createRun(
  target: {
    kind: string;
    /** Kubernetes API group; empty means the core API group. */
    group: string;
    namespace: string;
    name: string;
    // The backend validates this issue against the investigated resource.
    issueId?: string;
    // Start a new session rather than continuing whatever the backend would
    // otherwise hand back for this target. Inert for Radar's own backend, which
    // only ever continues an in-flight run — and that one is never bypassed.
    fresh?: boolean;
    question?: string;
    namespaces?: string[];
    lookBack?: string;
    askedAt?: string;
  },
  opts?: {
    agent?: string;
    profile?: ExecutionProfile;
    model?: string;
    effort?: string;
    /** Per-turn limit for this run only; omit for the server default. */
    turnTimeoutSeconds?: number;
  },
): Promise<RunSummary> {
  const res = await fetch(RUNS(), {
    method: "POST",
    credentials: getCredentialsMode(),
    headers: { "Content-Type": "application/json", ...getAuthHeaders(), ...connectionHeaders(connectionHeaderValue()) },
    body: JSON.stringify({ ...target, ...opts }),
  });
  if (!res.ok) throw await diagnoseError(res);
  return res.json();
}

export interface RunsResponse {
  runs: RunSummary[];
  // Persistence stopped working (disk error) — history will NOT survive a
  // restart; the UI should say so instead of letting the user assume otherwise.
  historyDegraded?: boolean;
}

// listRuns returns all server-side runs (newest first) — the source of truth for
// the recent-investigations list.
export async function listRuns(signal?: AbortSignal): Promise<RunsResponse> {
  const res = await fetch(RUNS(), {
    credentials: getCredentialsMode(),
    headers: getAuthHeaders(),
    signal,
  });
  if (!res.ok) throw await diagnoseError(res);
  const d = await res.json();
  return { runs: d.runs ?? [], historyDegraded: !!d.historyDegraded };
}

// getRun resolves a stable run id directly. Deep links use this rather than
// relying on a bounded history page to happen to contain the target.
export async function getRun(
  id: string,
  signal?: AbortSignal,
): Promise<RunSummary> {
  const res = await fetch(`${RUNS()}/${encodeURIComponent(id)}`, {
    credentials: getCredentialsMode(),
    headers: getAuthHeaders(),
    signal,
  });
  if (!res.ok) throw await diagnoseError(res);
  return res.json();
}

// recordConsent acknowledges the current disclosure for an execution profile, server-side.
export async function recordConsent(surface: string): Promise<void> {
  const res = await fetch(`${getApiBase()}/diagnose/consent`, {
    method: "POST",
    credentials: getCredentialsMode(),
    headers: { "Content-Type": "application/json", ...getAuthHeaders() },
    body: JSON.stringify({ surface }),
  });
  if (!res.ok) throw await diagnoseError(res);
}

// clearHistory wipes the persisted investigation history (finished runs); live
// investigations survive.
export async function clearHistory(): Promise<void> {
  const res = await fetch(`${getApiBase()}/diagnose/history/clear`, {
    method: "POST",
    credentials: getCredentialsMode(),
    headers: getAuthHeaders(),
  });
  if (!res.ok) throw await diagnoseError(res);
}

// addTurn appends a follow-up (question) or an apply turn (apply + confirmed fix).
export async function addTurn(
  id: string,
  body: {
    question?: string;
    apply?: boolean;
    fix?: string;
    verify?: boolean;
    explainAssessment?: number;
  },
): Promise<void> {
  const res = await fetch(`${RUNS()}/${id}/turns`, {
    method: "POST",
    credentials: getCredentialsMode(),
    headers: { "Content-Type": "application/json", ...getAuthHeaders(), ...connectionHeaders(connectionHeaderValue()) },
    body: JSON.stringify(body),
  });
  if (!res.ok) throw await diagnoseError(res);
}

// stopRun cancels a run's in-flight agent.
export async function stopRun(id: string): Promise<void> {
  await fetch(`${RUNS()}/${id}/stop`, {
    method: "POST",
    credentials: getCredentialsMode(),
    headers: getAuthHeaders(),
  }).catch(() => {});
}

export interface SubscribeHandlers {
  onEvent: (ev: DiagnoseStreamEvent, sequence?: number) => void;
  // EventSource fires open before each initial/reconnect replay. Together with
  // replay_complete this brackets history so consumers can rebuild silently.
  onReplayStart?: () => void;
  onClosed?: (reason: "run_closed" | "unavailable") => void;
}

/**
 * Subscribes to a run's event stream: the server replays everything (so a fresh
 * tab reconstructs the whole transcript) then streams live. Closing this only
 * unsubscribes — the run keeps running server-side. The EventSource auto-reconnects
 * on transient errors (resuming via Last-Event-ID); a "closed" event means the run
 * is gone, so we stop for good.
 */
export function subscribeRun(
  id: string,
  handlers: SubscribeHandlers,
): () => void {
  const es = new EventSource(`${RUNS()}/${id}/stream`, {
    withCredentials: getCredentialsMode() === "include",
  });
  let closed = false;
  const close = () => {
    if (closed) return;
    closed = true;
    es.close();
  };
  const dispatch = (e: MessageEvent) => {
    // close() can run while an earlier SSE callback is being dispatched. Ignore
    // any already-queued trailing frame (notably the server's `closed` sentinel
    // after a permanent history_unavailable) so it cannot replace the specific
    // failure explanation with a generic eviction state.
    if (closed) return;
    let ev: DiagnoseStreamEvent;
    try {
      ev = JSON.parse(e.data);
    } catch {
      return;
    }
    if (ev.type === "closed") {
      close();
      handlers.onClosed?.("run_closed");
      return;
    }
    const sequence = Number(e.lastEventId);
    handlers.onEvent(
      ev,
      Number.isSafeInteger(sequence) && sequence > 0 ? sequence : undefined,
    );
    // Hydration failures stay inside the SSE protocol. Retryable failures end
    // this response and let native EventSource reconnect without advancing its
    // cursor; a permanent failure must stop that reconnect loop after the UI
    // receives the explanatory event.
    if (ev.type === "history_unavailable" && ev.retryable !== true) close();
  };
  es.onopen = () => handlers.onReplayStart?.();
  for (const t of [
    "turn",
    "phase",
    "step",
    "thinking",
    "done",
    "error",
    "closed",
    "history_unavailable",
    "replay_complete",
  ] as const) {
    es.addEventListener(t, dispatch);
  }
  es.onerror = () => {
    if (closed) return;
    // A permanent failure (readyState CLOSED) means the run is gone — a 404 because
    // it was evicted (retention cap) or lost on a server restart. Surface it as
    // closed so the view shows a "no longer available" state instead of a silent
    // blank. Transient blips stay CONNECTING and auto-reconnect (Last-Event-ID
    // replays only what we missed), so leave those to EventSource.
    if (es.readyState === EventSource.CLOSED) {
      close();
      handlers.onClosed?.("unavailable");
    }
  };
  return close;
}
