// The single controller for the AI assistant surface. One instance app-wide:
// the per-resource "Investigate" button and the global top-bar entry both dispatch
// here. Investigations are durable, server-side jobs (see internal/ai RunManager);
// this provider lists them, tracks which one is focused, and owns the push-content
// layout. The run lifetime is the server's, so closing/navigating never kills one.
import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
  type Dispatch,
  type ReactNode,
  type SetStateAction,
} from "react";
import {
  MemoryRouter,
  useInRouterContext,
  useLocation,
  useNavigate,
} from "react-router-dom";
import {
  fetchAgents,
  getRun,
  listRuns,
  createRun,
  recordConsent,
  DiagnoseError,
  investigationRefusal,
  investigationCapacity,
  MIN_TURN_TIMEOUT_SECONDS,
  MAX_TURN_TIMEOUT_SECONDS,
} from "../../api/diagnose";
import { getApiBase } from "../../api/config";
import {
  connectionHeaderValue,
  useCurrentConnectionId,
} from "../../api/connectionBinding";
import { useContexts } from "../../api/client";
import {
  type InvestigationRefusal,
  type RunSummary,
  type AgentInfo,
  type ExecutionProfile,
} from "../../api/diagnose";
import { isQuestionOnly, runTargetKey } from "./target";
import {
  type LastInvestigation,
  lastInvestigations,
} from "./lastInvestigation";
import { isExampleInvestigation } from "./exampleInvestigation";
import { knownKindForPluralWithGroup } from "../../utils/navigation";
import { pageWidth } from "../../utils/desktop-zoom";

export interface Target {
  kind: string;
  /** Kubernetes API group; empty means core. */
  group: string;
  namespace: string;
  name: string;
  /** The issue this investigation is for, when it came from an issue. Hosts
   *  that group sessions by issue key on it; the rest carry it and ignore it. */
  issueId?: string;
  /** Start a new session instead of continuing one the backend would otherwise
   *  return for this target. Rides here rather than as a separate argument so
   *  the consent-deferred path replays one object — a parallel "was it fresh?"
   *  state is a thing that can fall out of sync with the target it describes. */
  fresh?: boolean;
  /** The engineer's question. With an empty kind and name, the run is about
   *  the question alone. */
  question?: string;
  namespaces?: string[];
  lookBack?: string;
  /** When the question was first asked, for a run that re-runs or narrows
   *  an earlier one; absent means now. */
  askedAt?: string;
  /** Started from the question composer, which hands its draft over to the
   *  start: a start that never becomes a run gives the question back. */
  fromComposer?: boolean;
  /** The cluster the start was made in; set when it is opened. */
  context?: string;
}
export type DiagnoseView = "home" | "investigation";

// What the question composer opens with when something hands it a start:
// the resource to pin, the words typed so far. seq makes a second hand-off
// with the same content still land.
export interface QuestionDraft {
  seq: number;
  text?: string;
  pin?: { kind: string; group: string; namespace: string; name: string };
  namespaces?: string[];
  lookBack?: string;
  /** A question handed back because its start never became a run: a
   *  composer already holding other words keeps them. */
  restore?: boolean;
  /** Open the resource picker with it: choose the resource to ask about. */
  pickResource?: boolean;
  /** When the handed-over question was first asked; kept while its words are. */
  askedAt?: string;
  /** The cluster the pin and namespaces were chosen in. */
  context?: string;
  /** A hand-off that brings no words of its own (Ask about a resource):
   *  whatever the engineer already wrote stays. */
  keepWords?: boolean;
}

// Setup readiness of local AI investigations, derived from the agents API:
//  - "ready":         an agent is installed and the engine is running (available)
//  - "needs-install": the feature is supported here but no agent CLI is installed
//  - "needs-restart": a supported agent is installed but investigations are
//                     still off. The server picks up new installs whenever the
//                     agent list is fetched, so locally this means RADAR_AI_CLI_BIN
//                     pins the engine to a file Radar can't run (cliOverride); an
//                     embedding host may report it when its own runner is down
//  - "off":           not available in this deployment (proxy/OIDC auth, --no-mcp,
//                     or an embed host) — no install nudge would help
//  - "unknown":       the agents probe hasn't answered (in flight, or it failed
//                     and was swallowed). Nothing about the machine or the
//                     deployment is established yet, so say nothing about either
export type DiagnoseSetup =
  "ready" | "needs-install" | "needs-restart" | "off" | "unknown";

interface DiagnoseCtx {
  available: boolean; // an agent CLI is present (button/entry gate)
  setupState: DiagnoseSetup; // readiness for the setup nudge (see DiagnoseSetup)
  // Why setupState is "off", when the server says: a team installation
  // ("shared") versus the MCP mount being off ("no-mcp").
  unavailableReason: "" | "shared" | "no-mcp";
  // Re-reads the agent list; the server turns investigations on if a CLI was
  // installed since the last check. Resolves once the new state is applied.
  recheckAgents: () => Promise<void>;
  checkingAgents: boolean;
  // The latest agent check failed to reach the server, so nothing about the
  // machine is known from it.
  agentsCheckFailed: boolean;
  // RADAR_AI_CLI_BIN is set; with "needs-restart" it is what's broken.
  cliOverride: boolean;
  agentLabel: string; // label of the selected agent, e.g. "Claude Code"
  hosted: boolean; // selected agent runs on the host's backend, not this machine
  questions: boolean; // the selected agent accepts a question without a resource
  targetQuestions: boolean; // the agent accepts a question pinned to a resource
  agents: AgentInfo[]; // supported agents detected on PATH (for the picker)
  selectedAgent: string; // name of the chosen backend ("claude"/"codex")
  setSelectedAgent: (name: string) => void;
  profile: ExecutionProfile;
  setProfile: (v: ExecutionProfile) => void;
  model: string; // optional model override ("" = the agent's own default)
  setModel: (v: string) => void;
  effort: string; // optional Codex reasoning effort ("" = default)
  setEffort: (v: string) => void;
  // Per-run timeout override kept in this tab's session storage. Null uses
  // the server default; existing runs keep the override they started with.
  turnTimeoutSeconds: number | null;
  defaultTurnTimeoutSeconds: number | null;
  setTurnTimeoutSeconds: (seconds: number | null) => void;
  view: DiagnoseView;
  activeRunId: string | null;
  runs: RunSummary[];
  runsLoaded: boolean; // first runs fetch landed (gates missing-run states)
  runsLoadFailed: boolean; // latest runs fetch failed (poll keeps retrying)
  historyDegraded: boolean; // persistence broke — history won't survive a restart
  needsConsent: boolean; // a start is pending the one-time consent
  pendingTarget: Target | null; // what that pending start is about
  startError: string | null;
  // The host's refusal behind startError, when it sent one, so the surface can
  // offer the host's action beside the message.
  startRefusal: InvestigationRefusal | null;
  // Set when the start failed because every investigation slot is taken: the
  // start to retry once one is free, how many run at once, and the cluster
  // the start was refused in.
  startCapacity: StartCapacity | null;
  // Kept apart from startError: the consent card renders this as "why your
  // approval was refused", and a run-start failure landing in the same slot
  // would be read as exactly that — the two paths don't share a lifecycle.
  consentError: string | null;
  openInvestigation: (t: Target) => void;
  openRun: (id: string) => void;
  openHome: () => void;
  // Opens Home's question composer with a resource pinned or words typed.
  openQuestion: (draft: Omit<QuestionDraft, "seq">) => void;
  // Keeps the composer's unsent content when it unmounts, without handing it
  // back to the composer as a new start.
  saveQuestionDraft: (draft: Omit<QuestionDraft, "seq">) => void;
  questionDraft: QuestionDraft | null;
  openWorkspace: (runID?: string | null) => void;
  restoreWorkspace: () => void;
  canRestoreWorkspace: boolean;
  goHome: () => void;
  close: () => void;
  dismissForNavigation: () => void;
  approveConsent: () => void;
  cancelConsent: () => void;
  refreshRuns: () => void;
  updateRunSummary: (run: RunSummary) => void;
  dismissError: () => void;
}

// Layout state is a SEPARATE context from the business state above. The app shell
// (App) consumes only this to position the panel + reserve the content gutter, and
// its value is memoized on layout-only deps — so the panel's 4s run-poll (which
// churns the business context) doesn't re-render the whole shell.
interface DiagnoseLayoutCtx {
  open: boolean;
  close: () => void;
  dismissForNavigation: () => void;
  contentGutter: number; // px right-gutter for the content area when docked (0 = overlay/closed)
  maximized: boolean;
  fullWidthForced: boolean; // the viewport cannot show the app beside the panel
  setMaximized: Dispatch<SetStateAction<boolean>>;
  panelWidth: number;
  setPanelWidth: Dispatch<SetStateAction<number>>;
  panelNarrow: boolean; // viewport too tight to push → overlay
  panelBounds: { min: number; max: number };
  panelWidthKey: string;
  panelResizing: boolean; // the panel's edge is being dragged
  setPanelResizing: Dispatch<SetStateAction<boolean>>;
  runningKeys: ReadonlySet<string>; // resources with a live investigation (see runTargetKey)
  // The live run behind each running key, so "view it" opens that run rather
  // than starting another: a question someone asked about the resource
  // doesn't stand in for a fresh resource start.
  runningRunIds: ReadonlyMap<string, string>;
  runningCount: number;
  // The newest recent assessment of each resource on the cluster in use.
  lastInvestigations: ReadonlyMap<string, LastInvestigation>;
}

const Ctx = createContext<DiagnoseCtx | null>(null);
const LayoutCtx = createContext<DiagnoseLayoutCtx | null>(null);

export function useDiagnoseLayout(): DiagnoseLayoutCtx {
  const c = useContext(LayoutCtx);
  if (!c)
    throw new Error("useDiagnoseLayout must be used within DiagnoseProvider");
  return c;
}

export function useDiagnose(): DiagnoseCtx {
  const c = useContext(Ctx);
  if (!c) throw new Error("useDiagnose must be used within DiagnoseProvider");
  return c;
}

const MIN_W = 400;
const MAX_W = 1100;
const PANEL_BOUNDS = { min: MIN_W, max: MAX_W }; // stable ref for the layout context
const WIDTH_KEY = "radar-ai-panel-width";
// Consent is machine-scoped and lives server-side (~/.radar): it gates a
// machine-scoped action (spawn this machine's agent CLI, persist transcripts to
// this machine's disk), so one acknowledgment covers this panel AND the
// `radar diagnose` CLI. The execution profile selects the disclosure because
// it determines the actual access available to the agent process.
const AGENT_KEY = "radar-ai-agent";
const PROFILE_KEY = "radar-ai-profile";
// Set once Cursor's stored profile has been looked at, or the user has picked a
// profile themselves.
const CURSOR_SAFEGUARDS_KEY = "radar-ai-cursor-safeguards";
const MODEL_KEY = "radar-ai-model";
const EFFORT_KEY = "radar-ai-effort";
// Session storage, not localStorage: a turn-limit override is for this
// browser tab and must not silently become another user's default.
const TURN_TIMEOUT_KEY = "radar-ai-turn-timeout-seconds";
// Push (reflow the app left) only while the app keeps at least this much width to
// the LEFT of the panel (nav rail ~176 + a usable content floor); otherwise overlay.
// Panel-width-aware on purpose: a static viewport cutoff ignored the (resizable)
// panel width and could push the app to near-zero. We don't fight to keep every-
// thing on screen on small displays — below this, the panel floats over instead.
const MIN_APP_LEFT_OF_PANEL = 900;
// An overlay that leaves less than this much of the app visible beside it
// hides what it overlays without showing more of itself; fill the content
// area instead. Radar's own minimum width is about 856px, so this is the
// drawer's floor: below it the investigation is the screen.
const MIN_APP_PEEK_BESIDE_OVERLAY = 320;
// resolveSetupState is the ONE mapping from the agents probe to what every
// surface renders. Exported so it can be pinned by test, since each state drives
// a different user-facing claim.
//
// "unknown" is not the same as "off". `eligible` starts false and the probe's
// catch leaves it that way, so without a separate state a pending or failed
// request reads as a confirmed deployment restriction. A non-empty agent list
// while the engine is off means a drivable CLI appeared after Radar booted.
export function resolveSetupState({
  available,
  eligibilityResolved,
  eligible,
  supportedAgentCount,
}: {
  available: boolean;
  eligibilityResolved: boolean;
  eligible: boolean;
  supportedAgentCount: number;
}): DiagnoseSetup {
  if (available) return "ready";
  if (!eligibilityResolved) return "unknown";
  if (!eligible) return "off";
  return supportedAgentCount > 0 ? "needs-restart" : "needs-install";
}

export function investigationPanelFillsViewport(
  viewportWidth: number,
  panelWidth: number,
): boolean {
  return viewportWidth - panelWidth < MIN_APP_PEEK_BESIDE_OVERLAY;
}

const AGENT_LABELS: Record<string, string> = {
  claude: "Claude Code",
  codex: "Codex",
  gemini: "Gemini CLI",
  "cursor-agent": "Cursor Agent",
  opencode: "OpenCode",
};

export function agentLabelFor(name: string, fallbackLabel?: string): string {
  return AGENT_LABELS[name] || fallbackLabel || name || "your AI agent";
}

export interface StartCapacity {
  target: Target;
  limit: number;
  context?: string;
}

function startCapacity(
  error: unknown,
  target: Target,
): StartCapacity | undefined {
  const capacity = investigationCapacity(error);
  return capacity ? { target, ...capacity } : undefined;
}

// openDiagnoseSettings opens the Settings dialog (App.tsx listens for this DOM
// event) — the canonical home for AI investigation config.
export function openDiagnoseSettings() {
  window.dispatchEvent(
    new CustomEvent("radar:open-settings", { detail: { section: "ai" } }),
  );
}

// A stored "full-local" for Cursor may be the only profile an older CLI offers,
// not a choice. On a CLI that offers safeguards it moves there once; a pick
// made after that stands.
export function shouldMoveCursorToSafeguards(
  agent: string,
  profiles: ExecutionProfile[],
  storedProfile: ExecutionProfile,
  alreadyChecked: boolean,
): boolean {
  return (
    agent === "cursor-agent" &&
    profiles.includes("safeguarded") &&
    storedProfile === "full-local" &&
    !alreadyChecked
  );
}

function readStored(key: string): string | null {
  try {
    return localStorage.getItem(key);
  } catch {
    return null;
  }
}
function removeStored(key: string) {
  try {
    localStorage.removeItem(key);
  } catch {
    /* storage disabled */
  }
}
function writeStored(key: string, value: string) {
  try {
    localStorage.setItem(key, value);
  } catch {
    /* storage disabled — holds for this session */
  }
}
function readSessionStored(key: string): string | null {
  try {
    return sessionStorage.getItem(key);
  } catch {
    return null;
  }
}
function writeSessionStored(key: string, value: string) {
  try {
    sessionStorage.setItem(key, value);
  } catch {
    /* storage disabled — the in-memory state still covers this page */
  }
}
function removeSessionStored(key: string) {
  try {
    sessionStorage.removeItem(key);
  } catch {
    /* storage disabled */
  }
}
function readTurnTimeoutOverride(): number | null {
  const raw = readSessionStored(TURN_TIMEOUT_KEY);
  if (!raw || !/^\d+$/.test(raw)) return null;
  const seconds = Number(raw);
  if (
    !Number.isSafeInteger(seconds) ||
    seconds < MIN_TURN_TIMEOUT_SECONDS ||
    seconds > MAX_TURN_TIMEOUT_SECONDS ||
    seconds % 60 !== 0
  ) {
    return null;
  }
  return seconds;
}

const WORKSPACE_RETURN_STATE = "investigationWorkspaceReturn";
const WORKSPACE_RETURN_HISTORY_STEPS_STATE = "investigationReturnHistorySteps";
const INVALID_WORKSPACE_RUN_ID = "__invalid_workspace_run__";

function runIDFromSearch(search: string): string | null {
  try {
    return new URLSearchParams(search).get("ai-run");
  } catch {
    return null;
  }
}

export function workspaceRunIDFromPath(pathname: string): string | null {
  const match = pathname.match(/^\/investigations\/([^/]+)\/?$/);
  if (!match) return null;
  try {
    const id = decodeURIComponent(match[1]);
    return id && !id.includes("/") ? id : null;
  } catch {
    return null;
  }
}

export function isInvestigationWorkspacePath(pathname: string): boolean {
  return /^\/investigations(?:\/.*)?$/.test(pathname);
}

export function investigationWorkspacePath(runID: string | null): string {
  return runID
    ? `/investigations/${encodeURIComponent(runID)}`
    : "/investigations";
}

export function investigationWorkspaceSearch(search: string): string {
  const current = new URLSearchParams(search);
  const next = new URLSearchParams();
  const org = current.get("org");
  if (org) next.set("org", org);
  const namespaces = current.get("namespaces");
  if (namespaces) next.set("namespaces", namespaces);
  const value = next.toString();
  return value ? `?${value}` : "";
}

function safeWorkspaceReturn(
  state: unknown,
  origin = window.location.origin,
): string | null {
  if (!state || typeof state !== "object") return null;
  const value = (state as Record<string, unknown>)[WORKSPACE_RETURN_STATE];
  if (typeof value !== "string" || !value.startsWith("/")) return null;
  try {
    const url = new URL(value, origin);
    if (url.origin !== origin || url.pathname.startsWith("//")) return null;
    return `${url.pathname}${url.search}${url.hash}`;
  } catch {
    return null;
  }
}

export function investigationWorkspaceRestorePath(
  state: unknown,
  focusedRunID: string | null,
  origin = window.location.origin,
): string | null {
  const target = safeWorkspaceReturn(state, origin);
  if (!target) return null;
  const url = new URL(target, origin);
  if (focusedRunID && focusedRunID !== INVALID_WORKSPACE_RUN_ID) {
    url.searchParams.set("ai-run", focusedRunID);
  } else {
    url.searchParams.delete("ai-run");
  }
  return `${url.pathname}${url.search}${url.hash}`;
}

export function shouldExitUnavailableWorkspace(
  pathname: string,
  agentsResolved: boolean,
  eligible: boolean,
): boolean {
  return agentsResolved && !eligible && isInvestigationWorkspacePath(pathname);
}

export function investigationWorkspaceNavigationState(options?: {
  returnPath?: string | null;
  drawerOrigin?: boolean;
  closeHistorySteps?: number;
}): Record<string, string> | undefined {
  const state: Record<string, string> = {};
  if (options?.returnPath) state[WORKSPACE_RETURN_STATE] = options.returnPath;
  if (options?.closeHistorySteps && options.closeHistorySteps > 0) {
    state[WORKSPACE_RETURN_HISTORY_STEPS_STATE] = String(
      options.closeHistorySteps,
    );
  }
  return Object.keys(state).length > 0 ? state : undefined;
}

function workspaceReturnHistorySteps(state: unknown): number | null {
  if (!state || typeof state !== "object") return null;
  const raw = (state as Record<string, unknown>)[
    WORKSPACE_RETURN_HISTORY_STEPS_STATE
  ];
  if (typeof raw !== "string" || !/^\d+$/.test(raw)) return null;
  const steps = Number(raw);
  return steps > 0 ? steps : null;
}

// Fleet pages host the panel against a cluster-scoped API while remaining on a
// hub route such as /issues. Writing ?ai-run there would create a non-reloadable
// pseudo-link. The embedded /c/:id Radar tree and local Radar own their route and
// therefore keep the query as navigation state; Fleet copies run.radarUrl instead.
function diagnoseURLStateEnabled(browserURLState: boolean): boolean {
  if (!browserURLState) return false;
  const clusterScopedAPI = /\/c\/[^/]+\/api\/?$/.test(getApiBase());
  return !clusterScopedAPI || /^\/c\/[^/]+/.test(window.location.pathname);
}

interface DiagnoseProviderProps {
  children: ReactNode;
  browserURLState?: boolean;
  forceRouterURLState?: boolean;
  onFocusedRun?: (runID: string) => void;
}

function RoutedDiagnoseProvider({
  children,
  browserURLState = true,
  forceRouterURLState = false,
  onFocusedRun,
}: DiagnoseProviderProps) {
  const location = useLocation();
  const navigate = useNavigate();
  const locationRef = useRef(location);
  useEffect(() => {
    locationRef.current = location;
  }, [location]);
  const [available, setAvailable] = useState(false);
  const [eligible, setEligible] = useState(false);
  const [unavailableReason, setUnavailableReason] =
    useState<DiagnoseCtx["unavailableReason"]>("");
  const [agentEligibilityResolved, setAgentEligibilityResolved] =
    useState(false);
  const [agents, setAgents] = useState<AgentInfo[]>([]);
  const [consented, setConsented] = useState<Record<string, boolean>>({});
  const [selectedAgent, setSelectedAgentState] = useState<string>(
    () => readStored(AGENT_KEY) || "",
  );
  const [profile, setProfileState] = useState<ExecutionProfile>(
    () => (readStored(PROFILE_KEY) as ExecutionProfile) || "safeguarded",
  );
  const [model, setModelState] = useState<string>(
    () => readStored(MODEL_KEY) || "",
  );
  const [effort, setEffortState] = useState<string>(
    () => readStored(EFFORT_KEY) || "",
  );
  const [turnTimeoutSeconds, setTurnTimeoutSecondsState] = useState<number | null>(
    readTurnTimeoutOverride,
  );
  const [defaultTurnTimeoutSeconds, setDefaultTurnTimeoutSeconds] = useState<number | null>(null);
  const [open, setOpen] = useState(false);
  const [view, setView] = useState<DiagnoseView>("home");
  const [activeRunId, setActiveRunId] = useState<string | null>(null);
  const activeRunIdRef = useRef(activeRunId);
  activeRunIdRef.current = activeRunId;
  // A missing/revoked durable link is terminal until the user explicitly
  // navigates to it again. Keep polling the bounded history list (so a newly
  // shared run can reappear), but do not hammer the exact 404 endpoint every
  // four seconds while the unavailable state is already on screen.
  const unavailableRunIDsRef = useRef(new Set<string>());
  // Tracks whether the panel focus belongs to browser history. Fleet opens the
  // same panel on /issues, where URL state is deliberately disabled; a generic
  // panel launch must never be closed by the deep-link synchronization effect.
  const urlRunIdRef = useRef<string | null>(null);
  const workspaceRouteRef = useRef(false);
  const writeFocusedRunID = useCallback(
    (id: string | null, push: boolean) => {
      if (!forceRouterURLState && !diagnoseURLStateEnabled(browserURLState))
        return;
      const current = locationRef.current;
      urlRunIdRef.current = id;
      if (isInvestigationWorkspacePath(current.pathname)) {
        const returnSteps = workspaceReturnHistorySteps(current.state);
        const state =
          push && returnSteps
            ? {
                ...(current.state && typeof current.state === "object"
                  ? current.state
                  : {}),
                [WORKSPACE_RETURN_HISTORY_STEPS_STATE]: String(returnSteps + 1),
              }
            : current.state;
        navigate(
          {
            pathname: investigationWorkspacePath(id),
            search: investigationWorkspaceSearch(current.search),
            hash: current.hash,
          },
          { replace: !push, state },
        );
        return;
      }
      const params = new URLSearchParams(current.search);
      if (id) params.set("ai-run", id);
      else params.delete("ai-run");
      navigate(
        {
          pathname: current.pathname,
          search: params.toString(),
          hash: current.hash,
        },
        { replace: !push, state: current.state },
      );
    },
    [browserURLState, forceRouterURLState, navigate],
  );
  const [runs, setRuns] = useState<RunSummary[]>([]);
  const [runsLoaded, setRunsLoaded] = useState(false);
  const [listedAt, setListedAt] = useState(() => Date.now());
  const [runsLoadFailed, setRunsLoadFailed] = useState(false);
  const [historyDegraded, setHistoryDegraded] = useState(false);
  const [pendingTarget, setPendingTarget] = useState<Target | null>(null);
  // Where the consent card was opened, which is what its approval is for. Radar
  // can be talking to another cluster before the contexts list says so.
  const pendingFromRef = useRef<{ apiBase: string; connectionId?: string }>({
    apiBase: "",
  });
  // The question composer's content outside the composer, so a hand-off can
  // fill it and a start that never became a run (consent cancelled, a refused
  // start) hands the engineer's words back instead of losing them.
  const [questionDraft, setQuestionDraft] = useState<QuestionDraft | null>(
    null,
  );
  const consentApprovalRef = useRef(0);
  // The cluster in use now. A start waiting on consent names things in the
  // cluster it was made in; if the cluster changes first, it is dropped
  // rather than run against same-named things in the new one.
  const { data: contexts } = useContexts();
  const currentContext = contexts?.find((context) => context.isCurrent)?.name;
  const currentContextRef = useRef(currentContext);
  currentContextRef.current = currentContext;
  // A question that never became a run goes back to the composer, unless the
  // engineer has written something else there since.
  const giveQuestionBack = useCallback((t: Target) => {
    if (!t.fromComposer || !t.question) return;
    setQuestionDraft((previous) =>
      previous?.text?.trim()
        ? previous
        : {
            seq: (previous?.seq ?? 0) + 1,
            text: t.question,
            pin: t.name
              ? {
                  kind: t.kind,
                  group: t.group,
                  namespace: t.namespace,
                  name: t.name,
                }
              : undefined,
            // An empty list is an explicit "all namespaces", not "follow the
            // header": hand it back as it was.
            namespaces: t.namespaces,
            lookBack: t.lookBack,
            askedAt: t.askedAt,
            context: t.context,
            restore: true,
          },
    );
  }, []);
  const [startFailure, setStartFailure] = useState<{
    message: string;
    refusal: InvestigationRefusal | null;
    capacity?: StartCapacity;
  } | null>(null);
  const [consentError, setConsentError] = useState<string | null>(null);
  const [width, setWidth] = useState<number>(() => {
    try {
      const v = Number(localStorage.getItem(WIDTH_KEY));
      return v >= MIN_W && v <= MAX_W ? v : 560;
    } catch {
      return 560;
    }
  });
  const [panelResizing, setPanelResizing] = useState(false);
  const [maximized, setMaximized] = useState(false);
  const [viewportW, setViewportW] = useState(() =>
    typeof window !== "undefined" ? pageWidth() : 1920,
  );
  // Too tight to push (given the current, resizable panel width) → overlay instead.
  const narrow = viewportW - width < MIN_APP_LEFT_OF_PANEL;
  const fullWidthForced = investigationPanelFillsViewport(viewportW, width);

  const mountedRef = useRef(true);
  useEffect(() => {
    mountedRef.current = true;
    return () => {
      mountedRef.current = false;
    };
  }, []);
  const [checkingAgents, setCheckingAgents] = useState(false);
  const [agentsCheckFailed, setAgentsCheckFailed] = useState(false);
  const [cliOverride, setCliOverride] = useState(false);
  // A click and a window-focus re-check can overlap; only the newest one may
  // apply its answer, or a stale "nothing installed" could land last.
  const agentCheckSeq = useRef(0);
  // The agent in use now, picked by hand or by default. A check compares
  // against it, not just the stored pick, so seeing the same agent again
  // keeps the model and effort set for it.
  const agentInUseRef = useRef(selectedAgent);
  const recheckAgents = useCallback(async () => {
    const seq = ++agentCheckSeq.current;
    const latest = () => mountedRef.current && seq === agentCheckSeq.current;
    setCheckingAgents(true);
    try {
      const r = await fetchAgents();
      if (!latest()) return;
      setAgentsCheckFailed(false);
      setCliOverride(!!r.cliOverride);
      setDefaultTurnTimeoutSeconds(
        typeof r.turnTimeoutSeconds === "number" && r.turnTimeoutSeconds > 0
          ? r.turnTimeoutSeconds
          : null,
      );
      setConsented(r.consented ?? {});
      setEligible(!!r.eligible);
      setUnavailableReason(r.unavailableReason ?? "");
      const supported = r.agents.filter(
        (a) =>
          a.supported &&
          (a.hosted ||
            (!!a.profiles?.length &&
              a.profiles.every((p) => !!a.consentSurfaces?.[p]))),
      );
      setAvailable(r.enabled && supported.length > 0);
      setAgents(supported);
      // Keep the stored pick only if it's still installed; else default to the
      // first supported agent. Runs always name it, so the server's own default
      // doesn't apply.
      const stored = readStored(AGENT_KEY) || "";
      const next =
        stored && supported.some((a) => a.name === stored)
          ? stored
          : (supported[0]?.name ?? "");
      setSelectedAgentState(next);
      const profiles = supported.find((a) => a.name === next)?.profiles ?? [];
      const storedProfile =
        (readStored(PROFILE_KEY) as ExecutionProfile) || "safeguarded";
      if (!profiles.includes(storedProfile) && profiles[0]) {
        setProfileState(profiles[0]);
        writeStored(PROFILE_KEY, profiles[0]);
        // The installed Cursor CLI stopped offering safeguards, which nobody
        // chose: go back to them when a CLI that has them returns.
        if (next === "cursor-agent" && storedProfile === "safeguarded") {
          removeStored(CURSOR_SAFEGUARDS_KEY);
        }
      } else if (
        shouldMoveCursorToSafeguards(
          next,
          profiles,
          storedProfile,
          !!readStored(CURSOR_SAFEGUARDS_KEY),
        )
      ) {
        setProfileState("safeguarded");
        writeStored(PROFILE_KEY, "safeguarded");
      }
      if (next === "cursor-agent" && profiles.includes("safeguarded")) {
        writeStored(CURSOR_SAFEGUARDS_KEY, "1");
      }
      // Model/effort are agent-specific; if the agent changed, its values
      // don't apply to the new one (e.g. a Codex slug under Claude), so drop them.
      if (next !== agentInUseRef.current) {
        setModelState("");
        writeStored(MODEL_KEY, "");
        setEffortState("");
        writeStored(EFFORT_KEY, "");
      }
      agentInUseRef.current = next;
      setAgentEligibilityResolved(true);
    } catch {
      // Leaves the previous state in place; "unknown" until a probe answers.
      if (latest()) setAgentsCheckFailed(true);
    } finally {
      if (latest()) setCheckingAgents(false);
    }
  }, []);
  useEffect(() => {
    void recheckAgents();
  }, [recheckAgents]);

  const setModel = useCallback((v: string) => {
    setModelState(v);
    writeStored(MODEL_KEY, v);
  }, []);
  const setEffort = useCallback((v: string) => {
    setEffortState(v);
    writeStored(EFFORT_KEY, v);
  }, []);
  const setTurnTimeoutSeconds = useCallback((seconds: number | null) => {
    const valid =
      seconds !== null &&
      Number.isSafeInteger(seconds) &&
      seconds >= MIN_TURN_TIMEOUT_SECONDS &&
      seconds <= MAX_TURN_TIMEOUT_SECONDS &&
      seconds % 60 === 0;
    const next = valid ? seconds : null;
    setTurnTimeoutSecondsState(next);
    if (next === null) removeSessionStored(TURN_TIMEOUT_KEY);
    else writeSessionStored(TURN_TIMEOUT_KEY, String(next));
  }, []);
  const setSelectedAgent = useCallback(
    (name: string) => {
      setSelectedAgentState(name);
      writeStored(AGENT_KEY, name);
      agentInUseRef.current = name;
      const nextProfile = agents.find((agent) => agent.name === name)
        ?.profiles?.[0];
      if (nextProfile) {
        setProfileState(nextProfile);
        writeStored(PROFILE_KEY, nextProfile);
      }
      // Model + effort are agent-specific (Claude aliases vs Codex slugs); reset
      // to the new agent's default rather than carry an invalid value across.
      setModel("");
      setEffort("");
    },
    [agents, setModel, setEffort],
  );
  const setProfile = useCallback((v: ExecutionProfile) => {
    setProfileState(v);
    writeStored(PROFILE_KEY, v);
    writeStored(CURSOR_SAFEGUARDS_KEY, "1");
  }, []);

  const selectedAgentInfo = agents.find((a) => a.name === selectedAgent);
  const effectiveProfile = selectedAgentInfo?.profiles?.includes(profile)
    ? profile
    : (selectedAgentInfo?.profiles?.[0] ?? profile);
  const agentLabel = agentLabelFor(selectedAgent, selectedAgentInfo?.label);
  const hosted = !!selectedAgentInfo?.hosted;
  const questions = selectedAgentInfo?.questions === true;
  const targetQuestions = questions || selectedAgentInfo?.targetQuestions === true;
  // Hosted Radar uses its existing per-user disclosure surface and supplies its
  // own copy. Local agents use the execution profile as the consent contract.
  const consentSurface = hosted
    ? "standard"
    : (selectedAgentInfo?.consentSurfaces?.[effectiveProfile] ?? "");

  const setupState = resolveSetupState({
    available,
    eligibilityResolved: agentEligibilityResolved,
    eligible,
    supportedAgentCount: agents.length,
  });

  // Coming back from a terminal after installing a CLI is when to look again,
  // so the setup notice clears without the user hunting for a button.
  useEffect(() => {
    if (setupState === "ready" || setupState === "off") return;
    const onFocus = () => void recheckAgents();
    window.addEventListener("focus", onFocus);
    return () => window.removeEventListener("focus", onFocus);
  }, [setupState, recheckAgents]);

  useEffect(() => {
    const onResize = () => setViewportW(pageWidth());
    window.addEventListener("resize", onResize);
    window.addEventListener("radar:desktop-zoom", onResize);
    return () => {
      window.removeEventListener("resize", onResize);
      window.removeEventListener("radar:desktop-zoom", onResize);
    };
  }, []);

  // Fetches overlap (polling, focus, a cluster switch). One that started
  // before the list last changed is dropped, or an older snapshot could
  // restore cleared runs; a slow fetch still lands if nothing newer did.
  const listSeqRef = useRef(0);
  const appliedListSeqRef = useRef(0);
  const refreshRuns = useCallback(async () => {
    if (!available) return;
    const seq = ++listSeqRef.current;
    try {
      const r = await listRuns();
      if (seq < appliedListSeqRef.current) return;
      const focusedID = activeRunIdRef.current;
      let focusedRun: RunSummary | null = null;
      let retainFocusedSnapshot = false;
      const listedFocusedRun = focusedID
        ? r.runs.find((run) => run.id === focusedID)
        : undefined;
      if (focusedID && listedFocusedRun) {
        unavailableRunIDsRef.current.delete(focusedID);
      } else if (
        focusedID &&
        !isExampleInvestigation(focusedID) &&
        !unavailableRunIDsRef.current.has(focusedID)
      ) {
        try {
          // A stable deep link can target a retained run older than the bounded
          // history page. Refresh it directly too: its status and capabilities
          // must not freeze at the first snapshot while the panel stays open.
          focusedRun = await getRun(focusedID);
        } catch (error) {
          // The bounded list is still authoritative for everything else. A
          // missing/revoked focused run falls out and renders unavailable;
          // transient direct-fetch failures keep the last useful snapshot.
          const unavailable =
            error instanceof DiagnoseError && error.status === 404;
          if (unavailable) unavailableRunIDsRef.current.add(focusedID);
          retainFocusedSnapshot = !unavailable;
        }
      }
      if (seq < appliedListSeqRef.current) return;
      appliedListSeqRef.current = seq;
      setListedAt(Date.now());
      setRuns((prev) => {
        let nextRuns = r.runs;
        if (focusedRun) nextRuns = [focusedRun, ...nextRuns];
        if (focusedID && retainFocusedSnapshot) {
          const previous = prev.find((run) => run.id === focusedID);
          if (previous) nextRuns = [previous, ...nextRuns];
        }

        // openRun/start can focus and insert a run while the direct fetch above
        // is in flight. Preserve that newer focus instead of replacing it with
        // the snapshot for the run that was active when this refresh started.
        const currentFocusedID = activeRunIdRef.current;
        if (
          currentFocusedID &&
          currentFocusedID !== focusedID &&
          !nextRuns.some((run) => run.id === currentFocusedID)
        ) {
          const current = prev.find((run) => run.id === currentFocusedID);
          if (current) nextRuns = [current, ...nextRuns];
        }
        return nextRuns;
      });
      setRunsLoaded(true);
      setRunsLoadFailed(false);
      setHistoryDegraded(!!r.historyDegraded);
    } catch {
      if (seq < appliedListSeqRef.current) return;
      // Leave runsLoaded false (a missing-run verdict needs a real list) but
      // record the failure so the panel can say "retrying" instead of
      // pretending nothing happened. The 4s poll keeps retrying while open.
      setRunsLoadFailed(true);
    }
  }, [available]);
  const updateRunSummary = useCallback((run: RunSummary) => {
    setRuns((prev) =>
      prev.some((item) => item.id === run.id)
        ? prev.map((item) => (item.id === run.id ? run : item))
        : [run, ...prev],
    );
  }, []);

  // Hosts may need to bridge the focused run into chrome outside RadarApp's
  // router. Notify only after the server has returned a real run summary — a
  // URL-shaped id alone is not evidence that the run exists or is readable.
  const lastNotifiedRunIDRef = useRef<string | null>(null);
  useEffect(() => {
    if (
      !onFocusedRun ||
      !activeRunId ||
      lastNotifiedRunIDRef.current === activeRunId ||
      !runs.some((run) => run.id === activeRunId)
    ) {
      return;
    }
    lastNotifiedRunIDRef.current = activeRunId;
    onFocusedRun(activeRunId);
  }, [activeRunId, onFocusedRun, runs]);

  const runningRuns = runs.filter(
    (r) => r.status === "running" || r.status === "stopping",
  );
  // A content-stable signature of the resources with a live investigation,
  // so per-resource Investigate buttons only re-render when their live targets
  // change.
  // A plain resource run sorts after a question about the same resource, so
  // it is the one a key maps to when both are live.
  // A local run names the kubeconfig context it ran in, so a same-named
  // resource on another cluster isn't it. A hosted list is already one
  // cluster's and labels it differently. Until the cluster in use is known, a
  // live run can't be ruled out by it.
  const scopeByContext = !hosted && !!currentContext;
  const runningSig = runningRuns
    .filter(
      (r) =>
        !isQuestionOnly(r) && (!scopeByContext || r.context === currentContext),
    )
    .map(
      (r) =>
        `${runTargetKey(r.kind, r.namespace, r.name, r.group)}\t${r.question ? 0 : 1}\t${r.id}`,
    )
    .sort()
    // resourceKey itself is pipe-delimited; newlines and tabs cannot occur in
    // a Kubernetes group, Kind, namespace, or name.
    .join("\n");
  const runningRunIds = useMemo(
    () =>
      new Map(
        (runningSig ? runningSig.split("\n") : []).map((line) => {
          const [key, , id] = line.split("\t");
          return [key, id] as const;
        }),
      ),
    [runningSig],
  );
  const runningKeys = useMemo(
    () => new Set(runningRunIds.keys()),
    [runningRunIds],
  );
  const runningCount = runningRuns.length;
  const hasRunning = runningCount > 0;
  // The clock the cutoff reads moves on each fetch and hourly, so an entry
  // ages out while nothing polls.
  useEffect(() => {
    const t = setInterval(() => setListedAt(Date.now()), 60 * 60 * 1000);
    return () => clearInterval(t);
  }, []);
  // Serialized so the buttons re-render only when an entry changes, not on
  // every poll that returns a fresh array.
  const lastSig = JSON.stringify(
    hosted ? [] : [...lastInvestigations(runs, currentContext, listedAt)],
  );
  const lastInvestigationsByKey = useMemo(
    () => new Map<string, LastInvestigation>(JSON.parse(lastSig)),
    [lastSig],
  );

  // Keep the run list (statuses, new background runs) fresh while the surface is open
  // OR while any investigation is still running — so the button indicator stays live
  // after the panel is closed, and stops polling once everything has settled. One
  // fetch on mount catches runs already in flight from a prior page load.
  useEffect(() => {
    if (!available) return;
    refreshRuns();
    if (!open && !hasRunning) return;
    const t = setInterval(refreshRuns, 4000);
    return () => clearInterval(t);
  }, [open, available, hasRunning, refreshRuns]);

  // A resource shows its last investigation without the panel open, so the
  // list also catches up when the window comes back (another tab's run, a
  // cleared history, a failed first fetch) and when the cluster changes.
  useEffect(() => {
    if (!available) return;
    window.addEventListener("focus", refreshRuns);
    return () => window.removeEventListener("focus", refreshRuns);
  }, [available, refreshRuns]);
  const listedContextRef = useRef(currentContext);
  useEffect(() => {
    if (listedContextRef.current === currentContext) return;
    const switched = listedContextRef.current !== undefined;
    listedContextRef.current = currentContext;
    if (switched) refreshRuns();
  }, [currentContext, refreshRuns]);

  const consentedRef = useRef(consented);
  consentedRef.current = consented;

  // Monotonic token so an earlier createRun that resolves late can't steal focus
  // from a later click on a different resource (only the latest start wins).
  const startSeqRef = useRef(0);
  const startRunRef = useRef<(t: Target) => void>(() => {});
  startRunRef.current = (t: Target) => {
    const seq = ++startSeqRef.current;
    if (t.question && (!targetQuestions || (!questions && (!t.kind || !t.name)))) {
      giveQuestionBack(t);
      setStartFailure({
        refusal: null,
        message: targetQuestions
          ? "Choose a resource to investigate this question."
          : "This agent does not accept an opening question.",
      });
      return;
    }
    createRun(
      {
        kind: knownKindForPluralWithGroup(t.kind, t.group) ?? t.kind,
        group: t.group,
        namespace: t.namespace,
        name: t.name,
        issueId: t.issueId,
        fresh: t.fresh,
        question: t.question,
        namespaces: t.namespaces,
        lookBack: t.lookBack,
        askedAt: t.askedAt,
      },
      {
        agent: selectedAgent || undefined,
        profile: hosted ? undefined : effectiveProfile,
        model: model || undefined,
        effort: effort || undefined,
        turnTimeoutSeconds: hosted ? undefined : turnTimeoutSeconds ?? undefined,
      },
    )
      .then((run) => {
        setRuns((prev) =>
          prev.some((r) => r.id === run.id) ? prev : [run, ...prev],
        );
        if (seq !== startSeqRef.current) return;
        setActiveRunId(run.id);
        setView("investigation");
        writeFocusedRunID(run.id, true);
      })
      .catch((e) => {
        // The picked agent may have been uninstalled since the list was
        // fetched; refresh it so the picker shows what's installed now.
        void recheckAgents();
        if (seq !== startSeqRef.current) return;
        giveQuestionBack(t);
        setStartFailure({
          message:
            e instanceof DiagnoseError
              ? e.message
              : "Couldn't start the investigation.",
          refusal: investigationRefusal(e),
          capacity: startCapacity(e, t),
        });
      });
  };

  const openInvestigation = useCallback(
    (opened: Target) => {
      const t = {
        ...opened,
        context: opened.context ?? currentContextRef.current,
      };
      setStartFailure(null);
      setConsentError(null);
      setOpen(true);
      if (!hosted && !consentSurface) {
        setPendingTarget(null);
        setStartFailure({
          message:
            "Radar can’t run this agent with a verified execution profile.",
          refusal: null,
        });
        giveQuestionBack(t);
        setView("investigation");
        return;
      }
      if (!consentedRef.current[consentSurface]) {
        pendingFromRef.current = {
          apiBase: getApiBase(),
          connectionId: connectionHeaderValue(),
        };
        setPendingTarget(t);
        setView("investigation");
        return;
      }
      setView("investigation");
      startRunRef.current(t);
    },
    [consentSurface, hosted, giveQuestionBack],
  );
  const openRun = useCallback(
    (id: string) => {
      unavailableRunIDsRef.current.delete(id);
      // A start still in flight no longer owns the pane: its refusal must not
      // replace the run the user just chose.
      startSeqRef.current++;
      setStartFailure(null);
      setActiveRunId(id);
      setView("investigation");
      setOpen(true);
      writeFocusedRunID(id, true);
      if (isExampleInvestigation(id)) return;
      // A Fleet issue can point at a retained automatic run older than the
      // bounded history page. Resolve the exact id instead of waiting for list.
      getRun(id)
        .then(updateRunSummary)
        .catch((error) => {
          if (error instanceof DiagnoseError && error.status === 404) {
            unavailableRunIDsRef.current.add(id);
          }
          // The loaded-list state renders the durable unavailable message.
        });
    },
    [updateRunSummary, writeFocusedRunID],
  );

  // Browser navigation is the source of truth for presentation: a dedicated
  // /investigations route is the full investigations page, while ?ai-run keeps the
  // contextual drawer on its underlying page. Fetch exact ids rather than
  // assuming the bounded recent list contains them.
  useEffect(() => {
    if (!forceRouterURLState && !diagnoseURLStateEnabled(browserURLState))
      return;
    const workspace = isInvestigationWorkspacePath(location.pathname);
    // Eligibility is unresolved until the agent probe returns. Once it has
    // definitively resolved to off, investigations-page routes cannot render anything
    // useful; return to the app instead of leaving an eternal loading panel.
    if (agentEligibilityResolved && !eligible) {
      setActiveRunId(null);
      setView("home");
      setOpen(false);
      setMaximized(false);
      if (
        shouldExitUnavailableWorkspace(
          location.pathname,
          agentEligibilityResolved,
          eligible,
        )
      )
        navigate(
          {
            pathname: "/",
            search: investigationWorkspaceSearch(location.search),
          },
          { replace: true },
        );
      return;
    }
    const id = workspace
      ? workspaceRunIDFromPath(location.pathname)
      : runIDFromSearch(location.search);
    const invalidWorkspaceRun =
      workspace &&
      !id &&
      location.pathname.replace(/\/+$/, "") !== "/investigations";
    const previouslyURLFocused = urlRunIdRef.current;
    const wasWorkspace = workspaceRouteRef.current;
    workspaceRouteRef.current = workspace;

    setMaximized(workspace);
    const workspaceChanged = wasWorkspace !== workspace;
    if (id && id === previouslyURLFocused && !workspaceChanged) return;
    if (!id) {
      urlRunIdRef.current = null;
      if (invalidWorkspaceRun) {
        setActiveRunId(INVALID_WORKSPACE_RUN_ID);
        setView("investigation");
        setOpen(true);
      } else if (workspace) {
        setActiveRunId(null);
        setView("home");
        setOpen(true);
      } else if (previouslyURLFocused || wasWorkspace) {
        setActiveRunId(null);
        setView("home");
        setOpen(false);
      }
      return;
    }

    if (!available) {
      // Preserve the URL-selected detail while agent availability is still
      // resolving. Leaving urlRunIdRef untouched ensures the availability
      // transition reruns this effect and fetches the exact run.
      setActiveRunId(id);
      setView("investigation");
      setOpen(true);
      return;
    }

    urlRunIdRef.current = id;
    unavailableRunIDsRef.current.delete(id);
    setStartFailure(null);
    setActiveRunId(id);
    setView("investigation");
    setOpen(true);
    if (isExampleInvestigation(id)) return;
    getRun(id)
      .then(updateRunSummary)
      .catch((error) => {
        if (error instanceof DiagnoseError && error.status === 404) {
          unavailableRunIDsRef.current.add(id);
        }
        // The list load owns the final missing/degraded state and keeps retrying.
      });
  }, [
    available,
    agentEligibilityResolved,
    browserURLState,
    eligible,
    forceRouterURLState,
    location.pathname,
    location.search,
    navigate,
    updateRunSummary,
    writeFocusedRunID,
  ]);

  // Leaving the detail pane drops the failure that belonged to it. startError
  // renders as the entire pane (maximized home still shows `detail`), where a
  // message about a resource you just navigated away from has nothing to attach
  // to and no way to be dismissed.
  const openHome = useCallback(() => {
    unavailableRunIDsRef.current.clear();
    setActiveRunId(null);
    setView("home");
    setStartFailure(null);
    setOpen(true);
    writeFocusedRunID(null, false);
  }, [writeFocusedRunID]);
  const openQuestion = useCallback(
    (draft: Omit<QuestionDraft, "seq">) => {
      setQuestionDraft((previous) =>
        draft.text === undefined
          ? {
              ...draft,
              text: previous?.text,
              askedAt: previous?.askedAt,
              keepWords: true,
              seq: (previous?.seq ?? 0) + 1,
            }
          : { ...draft, seq: (previous?.seq ?? 0) + 1 },
      );
      openHome();
    },
    [openHome],
  );
  const saveQuestionDraft = useCallback(
    (draft: Omit<QuestionDraft, "seq">) =>
      setQuestionDraft((previous) => ({ ...draft, seq: previous?.seq ?? 0 })),
    [],
  );
  const openWorkspace = useCallback(
    (preferredRunID?: string | null) => {
      setOpen(true);
      setStartFailure(null);
      if (!forceRouterURLState && !diagnoseURLStateEnabled(browserURLState)) {
        if (preferredRunID) {
          setActiveRunId(preferredRunID);
          setView("investigation");
        } else {
          setActiveRunId(null);
          setView("home");
        }
        setMaximized(true);
        return;
      }
      const current = locationRef.current;
      // The global entry remains visible on the investigations page. Treat clicking it
      // there as an idempotent reveal rather than pushing another page
      // entry and replacing the page that Close should return to.
      if (isInvestigationWorkspacePath(current.pathname)) {
        setMaximized(true);
        return;
      }
      // Global entry calls this without a run and always lands on the fresh Home.
      // Expanding a docked detail passes its focused run explicitly so the
      // presentation change does not discard the user's current context.
      const runID = preferredRunID ?? null;
      const state = {
        ...(current.state && typeof current.state === "object"
          ? current.state
          : {}),
        [WORKSPACE_RETURN_STATE]: `${current.pathname}${current.search}${current.hash}`,
      };
      navigate(
        {
          pathname: investigationWorkspacePath(runID),
          search: investigationWorkspaceSearch(current.search),
        },
        { state },
      );
    },
    [browserURLState, forceRouterURLState, navigate],
  );
  const routerURLStateEnabled =
    forceRouterURLState || diagnoseURLStateEnabled(browserURLState);
  const canRestoreWorkspace = routerURLStateEnabled
    ? isInvestigationWorkspacePath(location.pathname) &&
      !!activeRunId &&
      activeRunId !== INVALID_WORKSPACE_RUN_ID &&
      !!safeWorkspaceReturn(location.state)
    : maximized;
  const restoreWorkspace = useCallback(() => {
    if (!routerURLStateEnabled) {
      setMaximized(false);
      return;
    }
    const current = locationRef.current;
    const target = investigationWorkspaceRestorePath(
      current.state,
      activeRunIdRef.current,
    );
    if (target) navigate(target, { replace: true });
  }, [navigate, routerURLStateEnabled]);
  const goHome = useCallback(() => {
    unavailableRunIDsRef.current.clear();
    setActiveRunId(null);
    setView("home");
    setStartFailure(null);
    writeFocusedRunID(null, false);
  }, [writeFocusedRunID]);
  const dismissForNavigation = useCallback(() => {
    unavailableRunIDsRef.current.clear();
    setOpen(false);
    setView("home");
    setStartFailure(null);
  }, []);
  const close = useCallback(() => {
    unavailableRunIDsRef.current.clear();
    setOpen(false);
    const current = locationRef.current;
    if (isInvestigationWorkspacePath(current.pathname)) {
      const historySteps = workspaceReturnHistorySteps(current.state);
      if (historySteps) {
        navigate(-historySteps);
        return;
      }
      const returnPath = safeWorkspaceReturn(current.state);
      if (returnPath) {
        const url = new URL(returnPath, window.location.origin);
        url.searchParams.delete("ai-run");
        navigate(`${url.pathname}${url.search}${url.hash}`, { replace: true });
      } else {
        navigate("/", { replace: true });
      }
      return;
    }
    writeFocusedRunID(null, false);
  }, [navigate, writeFocusedRunID]);
  const dropPendingStart = useCallback(
    (t: Target) => {
      consentApprovalRef.current++;
      giveQuestionBack(t);
      setPendingTarget(null);
      setConsentError(null);
      if (!activeRunIdRef.current) setView("home");
    },
    [giveQuestionBack],
  );
  // A start opened before the cluster was known belongs to the first one known,
  // so a later switch still drops it.
  const pendingMovedOn = useCallback((t: Target) => {
    const from = pendingFromRef.current;
    from.connectionId ??= connectionHeaderValue();
    return (
      from.apiBase !== getApiBase() ||
      from.connectionId !== connectionHeaderValue() ||
      (!!t.context &&
        !!currentContextRef.current &&
        t.context !== currentContextRef.current)
    );
  }, []);
  const connectionId = useCurrentConnectionId();
  useEffect(() => {
    if (!pendingTarget) return;
    if (pendingMovedOn(pendingTarget)) dropPendingStart(pendingTarget);
    else if (!pendingTarget.context && currentContext)
      setPendingTarget({ ...pendingTarget, context: currentContext });
  }, [
    connectionId,
    currentContext,
    pendingTarget,
    pendingMovedOn,
    dropPendingStart,
  ]);
  const consentBusyRef = useRef(false);
  const approveConsent = useCallback(() => {
    if (consentBusyRef.current) return;
    if (!consentSurface) {
      setConsentError("Radar can’t record consent for this agent.");
      return;
    }
    const t = pendingTarget;
    if (t && pendingMovedOn(t)) {
      dropPendingStart(t);
      return;
    }
    consentBusyRef.current = true;
    setConsentError(null);
    const approval = ++consentApprovalRef.current;
    // The server ENFORCES consent at start, so the acknowledgment must land
    // before the run request — awaiting also makes it durable for the CLI.
    recordConsent(consentSurface)
      .then(() => {
        setConsented((prev) => ({ ...prev, [consentSurface]: true }));
        // Cancelled while the acknowledgment was in flight, or the cluster
        // changed under it: consent is recorded, but the start never runs.
        if (approval !== consentApprovalRef.current) return;
        if (t && pendingMovedOn(t)) {
          dropPendingStart(t);
          return;
        }
        // Cleared only on success: a failed write keeps the consent card up
        // (needsConsent = !!pendingTarget) so "try again" works in place.
        setPendingTarget(null);
        if (t) startRunRef.current(t);
      })
      .catch((e) => {
        // The server's message, when it has one. A host that records consent
        // above the individual refuses whoever isn't allowed to grant it, and
        // only its message can say who is — "try again" sends them at something
        // that can never succeed.
        setConsentError(
          e instanceof DiagnoseError && e.message
            ? e.message
            : "Couldn't record your consent — try again.",
        );
      })
      .finally(() => {
        consentBusyRef.current = false;
      });
  }, [consentSurface, pendingTarget, pendingMovedOn, dropPendingStart]);
  const cancelConsent = useCallback(() => {
    consentApprovalRef.current++;
    if (pendingTarget) giveQuestionBack(pendingTarget);
    setPendingTarget(null);
    setConsentError(null);
    setOpen(true);
    if (!activeRunIdRef.current) setView("home");
  }, [pendingTarget, giveQuestionBack]);
  const dismissError = useCallback(() => setStartFailure(null), []);

  // Reserve a right gutter on the CONTENT area (not the navbar/rail — those stay
  // global and static) so docked content reflows beside the panel. Wide viewports
  // only; maximized or too-narrow → the panel overlays, no gutter.
  const contentGutter = open && !narrow && !maximized ? width : 0;

  const value: DiagnoseCtx = {
    available,
    setupState,
    unavailableReason,
    recheckAgents,
    checkingAgents,
    agentsCheckFailed,
    cliOverride,
    agentLabel,
    hosted,
    questions,
    targetQuestions,
    agents,
    selectedAgent,
    setSelectedAgent,
    profile: effectiveProfile,
    setProfile,
    model,
    setModel,
    effort,
    setEffort,
    turnTimeoutSeconds,
    defaultTurnTimeoutSeconds,
    setTurnTimeoutSeconds,
    view,
    activeRunId,
    runs,
    runsLoaded,
    runsLoadFailed,
    historyDegraded,
    // pendingTarget is set ONLY when the current agent's consent is missing, and
    // cleared on approve/cancel — so its presence is exactly "consent needed now".
    needsConsent: !!pendingTarget,
    pendingTarget,
    startError: startFailure?.message ?? null,
    startRefusal: startFailure?.refusal ?? null,
    startCapacity: startFailure?.capacity ?? null,
    consentError,
    openInvestigation,
    openRun,
    openHome,
    openQuestion,
    saveQuestionDraft,
    questionDraft,
    openWorkspace,
    restoreWorkspace,
    canRestoreWorkspace,
    goHome,
    close,
    dismissForNavigation,
    approveConsent,
    cancelConsent,
    refreshRuns,
    updateRunSummary,
    dismissError,
  };

  // Layout value memoized on layout-only deps (setters/bounds/key are stable), so
  // the 4s run-poll churning `value` above doesn't re-render the app shell, which
  // consumes ONLY this. The panel itself is rendered by the shell (App) as an
  // absolute slot in the body frame — not here.
  const layout = useMemo<DiagnoseLayoutCtx>(
    () => ({
      open,
      close,
      dismissForNavigation,
      contentGutter,
      maximized,
      fullWidthForced,
      setMaximized,
      panelWidth: width,
      setPanelWidth: setWidth,
      panelNarrow: narrow,
      panelBounds: PANEL_BOUNDS,
      panelWidthKey: WIDTH_KEY,
      panelResizing,
      setPanelResizing,
      runningKeys,
      runningRunIds,
      runningCount,
      lastInvestigations: lastInvestigationsByKey,
    }),
    [
      open,
      close,
      dismissForNavigation,
      contentGutter,
      maximized,
      fullWidthForced,
      width,
      narrow,
      panelResizing,
      runningKeys,
      runningRunIds,
      runningCount,
      lastInvestigationsByKey,
      setMaximized,
      setWidth,
    ],
  );

  return (
    <Ctx.Provider value={value}>
      <LayoutCtx.Provider value={layout}>{children}</LayoutCtx.Provider>
    </Ctx.Provider>
  );
}

// Standalone consumers may not have a router, while full-app hosts already do.
// Supply one only when there is no surrounding routing context.
export function DiagnoseProvider(props: DiagnoseProviderProps) {
  const inRouter = useInRouterContext();
  if (inRouter) return <RoutedDiagnoseProvider {...props} />;
  return (
    <MemoryRouter>
      <RoutedDiagnoseProvider {...props} />
    </MemoryRouter>
  );
}
