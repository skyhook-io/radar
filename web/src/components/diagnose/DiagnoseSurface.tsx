// The right-docked shell of the AI surface. Two layouts:
//  - docked: a single-pane right column (app reflows left via the provider's push)
//  - expanded: the investigations page, a master-detail layout that fills ONLY the content area (does
//    not cover the left nav rail or top bar) — recent list on the left, the
//    selected investigation/report on the right.
import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import {
  Sparkles,
  X,
  Maximize2,
  Minimize2,
  Settings2,
  RotateCcw,
  PanelLeftOpen,
} from "lucide-react";
import { Tooltip } from "../ui/Tooltip";
import {
  ContinueInAgentButton,
  useContinueInAgentCommand,
} from "./ContinueInAgentButton";
import { useAnimatedUnmount } from "../../hooks/useAnimatedUnmount";
import {
  TRANSITION_BACKDROP,
  TRANSITION_DRAWER,
  TRANSITION_SIDE_PANEL,
  overlayTransitionStyle,
} from "../../utils/animation";
import {
  useDiagnose,
  useDiagnoseLayout,
  agentLabelFor,
  openDiagnoseSettings,
  type DiagnoseView,
  type Target,
} from "./DiagnoseContext";
import { useDiagnoseCustomization } from "../../context/DiagnoseCustomization";
import { InvestigationRefusalAction } from "./InvestigationRefusalAction";
import { InvestigationCapacityRecovery } from "./InvestigationCapacityNotice";
import { useNavCustomization } from "../../context/NavCustomization";
import { InvestigationView } from "./InvestigationView";
import type { InvestigationTimelineScope } from "./InvestigationEvidencePane";
import {
  InvestigationHome,
  RecentList,
  absoluteTime,
  statusWord,
} from "./Home";
import { AgentSetupNotice } from "./AgentSetupNotice";
import { AgentSetupCloudRow } from "../cloudHints/AgentSetupCloudRow";
import { useCloudHintsEnabled } from "../cloudHints/cloudHints";
import {
  EXAMPLE_INVESTIGATION_ID,
  EXAMPLE_INVESTIGATION_RUN,
  exampleInvestigationOffered,
  isExampleInvestigation,
} from "./exampleInvestigation";
import { AgentSigninNotice } from "./AgentSigninNotice";
import {
  useAgentSignin,
  useApproveAfterSignin,
} from "../../hooks/useAgentSignin";
import { ConsentCard } from "./parts";
import type { ConsentSubject } from "./AgentControls";
import { type RunSummary, type ExecutionProfile } from "../../api/diagnose";
import { useContexts } from "../../api/client";
import { useCurrentConnectionId } from "../../api/connectionBinding";
import { DialogHostOpenContext } from "@skyhook-io/k8s-ui/components/ui/DialogPortal";
import {
  formatInvestigationTarget,
  formatInvestigationTitle,
  formatQuestionScope,
  isQuestionOnly,
  rerunOpening,
} from "./target";
import type { DiagnosisResourceRef } from "./diagnoseEvidenceTypes";

function capWord(s: string): string {
  return s ? s[0].toUpperCase() + s.slice(1) : s;
}

// buildConfigLine renders the active AI config as the header subtitle. Codex shows
// its execution profile + effective reasoning effort (Default → medium); a model
// override is shown for either agent. Reflects a run's recorded settings, or the
// current defaults on Home.
function buildConfigLine(cfg: {
  agent?: string;
  profile?: ExecutionProfile;
  model?: string;
  effort?: string;
}): string {
  const parts = [agentLabelFor(cfg.agent ?? "")];
  if (cfg.profile) {
    parts.push(
      cfg.profile === "full-local" ? "Your agent setup" : "Radar safeguards",
    );
  }
  if (cfg.agent === "codex") {
    parts.push(`${capWord(cfg.effort || "medium")} effort`);
  }
  if (cfg.model) parts.push(capWord(cfg.model));
  return "via " + parts.join(" · ");
}

// The panel is an ABSOLUTE slot inside the app's body frame (the column under the
// header, right of the nav rail) — App renders it there and passes topInset (the
// header height; 0 in chromeless embeds). It shares that frame with the resource/
// Helm drawers, so it no longer floats viewport-fixed or DOM-measures the chrome.
// Whether the header offers a fresh re-run of the focused investigation.
// Every clause is a failure this button actually had:
//
//   view          Home is the fresh-entry surface, never a re-run action.
//   run           nothing to take a resource or question from.
//   running/stopping human starts reuse the live run. Automatic investigations
//                 are immutable, so they retain a separate fresh human start.
//   stale         the cluster connection it ran on has closed;
//                 the resource may not exist in the active context. Do not
//                 silently start a different-cluster investigation from here.
//   needsConsent  the consent card owns the surface until it's answered.
export function canRerunInvestigation(
  view: DiagnoseView,
  run: RunSummary | null,
  needsConsent: boolean,
): boolean {
  return (
    view === "investigation" &&
    !!run &&
    ((!!run.kind && !!run.name) || isQuestionOnly(run)) &&
    ((run.status !== "running" && run.status !== "stopping") ||
      run.trigger === "background") &&
    run.status !== "stale" &&
    !needsConsent
  );
}

// Home shows a list plus retained detail only when the surface has room.
// Keep these Tailwind literals aligned with the measured rail threshold.
// Detail uses one stable history toggle; below this width it opens an overlay.
export const INVESTIGATION_HISTORY_MIN_WIDTH = 1750;
export const MAXIMIZED_RUN_META_VISIBILITY_CLASS =
  "hidden @min-[1750px]/diagnose-surface:flex";
// The panel is a bounded absolute frame whose descendants own scrolling. If
// overflow remains visible here, a tall Activity/Findings tree contributes its
// full scroll height to the document even though the frame itself is viewport-
// sized, producing a large blank page tail below Radar. This applies equally to
// docked and maximized modes; their intended scroll roots are inside the frame.
export const DIAGNOSE_SURFACE_FRAME_CLASS =
  "@container/diagnose-surface absolute z-40 flex min-h-0 flex-col overflow-hidden border-l border-theme-border bg-theme-sheet shadow-drawer";

// The consent card names what it is about to investigate, so approving it is
// approving that run.
export function consentSubject(
  target: Target | null,
): ConsentSubject | undefined {
  if (!target) return undefined;
  if (isQuestionOnly(target)) {
    return {
      title: `“${formatInvestigationTitle(target)}”`,
      detail: formatQuestionScope(target),
      question: true,
    };
  }
  return {
    title: formatInvestigationTarget(target),
    detail: target.question ? `Asked: ${target.question}` : undefined,
  };
}

export function unavailableInvestigationMessage(embedded: boolean): string {
  return embedded
    ? "This investigation is unavailable. It may be private, your access may have changed, or its history may have been cleared. Check your account and organization, or ask the creator for access."
    : "This investigation is unavailable. It may have been removed, or its saved history may have been cleared.";
}

export function investigationHistoryIsPersistent(input: {
  maximized: boolean;
  view: DiagnoseView;
  surfaceWidth: number;
}): boolean {
  return (
    input.maximized &&
    (input.view === "home" ||
      input.surfaceWidth >= INVESTIGATION_HISTORY_MIN_WIDTH)
  );
}

export function investigationHeaderPresentation(input: {
  view: DiagnoseView;
  maximized: boolean;
  hasVisibleRunDetail: boolean;
}): {
  genericIdentityClass: string | null;
  detailIdentityClass: string | null;
  runActionsClass: string | null;
} {
  if (input.view !== "home") {
    return {
      genericIdentityClass: null,
      detailIdentityClass: "",
      runActionsClass: input.hasVisibleRunDetail ? "" : null,
    };
  }
  return {
    genericIdentityClass: "",
    detailIdentityClass: null,
    runActionsClass: null,
  };
}

function DiagnoseHeaderIdentity({
  className,
  title,
  configLine,
  runMeta,
  onOpenSettings,
}: {
  className: string;
  title: string;
  configLine: string;
  runMeta?: {
    label: string;
    labelClass: string;
    dateTime: string;
    time: string;
  };
  onOpenSettings: (() => void) | null;
}) {
  return (
    <div className={`flex min-w-0 items-center gap-3 ${className}`}>
      <div className="min-w-0 flex-1">
        <div className="min-w-0 truncate text-sm font-medium text-theme-text-primary">
          {title}
        </div>
        <div className="flex items-center gap-1 text-xs text-theme-text-tertiary">
          <span className="truncate">{configLine}</span>
          {onOpenSettings && (
            <Tooltip content="AI settings" position="bottom">
              <button
                onClick={onOpenSettings}
                className="shrink-0 rounded p-0.5 text-theme-text-tertiary hover:text-theme-text-primary"
                aria-label="AI settings"
              >
                <Settings2 className="h-3 w-3" />
              </button>
            </Tooltip>
          )}
        </div>
      </div>
      {runMeta ? (
        <div
          className={`${MAXIMIZED_RUN_META_VISIBILITY_CLASS} shrink-0 items-center gap-1 whitespace-nowrap text-[11px] tabular-nums text-theme-text-tertiary`}
        >
          <span className={`font-medium ${runMeta.labelClass}`}>
            {runMeta.label}
          </span>
          <span aria-hidden>·</span>
          <time dateTime={runMeta.dateTime}>{runMeta.time}</time>
        </div>
      ) : null}
    </div>
  );
}

export function openInvestigationEvidenceResource(
  ref: DiagnosisResourceRef,
  onOpenResource: (ref: DiagnosisResourceRef, runID?: string | null) => void,
  setMaximized: (maximized: boolean) => void,
  dismissDiagnose: () => void,
  dockedPanelWouldOverlay: boolean,
  activeRunID?: string,
) {
  revealInvestigationDestination(
    setMaximized,
    dismissDiagnose,
    dockedPanelWouldOverlay,
  );
  if (dockedPanelWouldOverlay) onOpenResource(ref, null);
  else if (activeRunID) onOpenResource(ref, activeRunID);
  else onOpenResource(ref);
}

// A destination must be visible after the handoff. On a wide canvas, restoring
// the docked panel leaves Radar and the investigation side by side. At tighter
// widths that same panel overlays the host content, so close it before
// navigating instead of making the click appear to do nothing.
function revealInvestigationDestination(
  setMaximized: (maximized: boolean) => void,
  dismissDiagnose: () => void,
  dockedPanelWouldOverlay: boolean,
) {
  if (dockedPanelWouldOverlay) {
    // Closing already exposes the destination; retain the user's maximized
    // preference for the next time they open investigations.
    dismissDiagnose();
  } else {
    setMaximized(false);
  }
}

// The last value seen while live. Closing the panel also clears the focused run
// and view, which would swap its content on the way out.
function useHeldValue<T>(value: T, live: boolean): T {
  const held = useRef(value);
  useLayoutEffect(() => {
    if (live) held.current = value;
  });
  return live ? value : held.current;
}

export function DiagnoseSurface({
  isOpen = true,
  topInset = 0,
  onOpenResource,
  onOpenTimeline,
  onOpenWorkspace,
  onBrowseIssues,
}: {
  /** False while the host keeps the closed panel mounted to slide it out. */
  isOpen?: boolean;
  topInset?: number;
  /** Resolves an evidence subject into the embedding Radar surface. */
  onOpenResource?: (ref: DiagnosisResourceRef, runID?: string | null) => void;
  /** Opens the embedding Radar Timeline for one resource's change history. */
  onOpenTimeline?: (scope: InvestigationTimelineScope) => void;
  /** Lets a host whose drawer lives outside Radar's route tree cross into it. */
  onOpenWorkspace?: () => void;
  /** Opens the canonical Issues surface for a first focused investigation. */
  onBrowseIssues?: () => void;
}) {
  const d = useHeldValue(useDiagnose(), isOpen);
  // A hosted agent runs on the host's backend, where a local CLI's sign-in
  // says nothing.
  const signin = useAgentSignin(
    d.selectedAgent,
    d.profile,
    d.needsConsent && !d.hosted,
  );
  const connectionId = useCurrentConnectionId();
  const consentActions = useApproveAfterSignin({
    approve: d.approveConsent,
    cancel: d.cancelConsent,
    signin,
    // Closing, or asking about something else, drops an approval still waiting
    // on the check: the card names what it approves. So does a new connection,
    // which may be to another cluster. The cluster's name is left out because it
    // can be filled in after the card shows.
    attemptKey: JSON.stringify([
      d.selectedAgent,
      d.profile,
      d.pendingTarget && { ...d.pendingTarget, context: undefined },
      isOpen,
      connectionId,
    ]),
  });
  const signinNotice =
    signin.status?.state === "signed-out" && signin.status.signinCmd ? (
      <AgentSigninNotice
        agentName={d.agentLabel}
        signinCmd={signin.status.signinCmd}
        rechecking={signin.rechecking}
        onRecheck={signin.recheck}
      />
    ) : null;
  const { data: contexts } = useContexts();
  const currentContext = contexts?.find((context) => context.isCurrent)?.name;
  const [historyCollapsed, setHistoryCollapsed] = useState(false);
  const [historyOverlayOpen, setHistoryOverlayOpen] = useState(false);
  const [surfaceWidth, setSurfaceWidth] = useState(0);
  const surfaceRef = useRef<HTMLDivElement>(null);
  const historyRef = useRef<HTMLElement>(null);
  const historyButtonRef = useRef<HTMLButtonElement>(null);
  useLayoutEffect(() => {
    const element = surfaceRef.current;
    if (!element) return;
    const observer = new ResizeObserver(() =>
      setSurfaceWidth(element.clientWidth),
    );
    setSurfaceWidth(element.clientWidth);
    observer.observe(element);
    return () => observer.disconnect();
  }, []);
  // Injected settings action: undefined = Radar's own Settings dialog;
  // null = hide the gear + links.
  const {
    consentCopy,
    onOpenSettings: hostOpenSettings,
    renderRunActions,
  } = useDiagnoseCustomization();
  const { embedded } = useNavCustomization();
  const openSettings =
    hostOpenSettings === undefined ? openDiagnoseSettings : hostOpenSettings;
  const {
    maximized,
    fullWidthForced,
    setMaximized,
    panelWidth: width,
    setPanelWidth: setWidth,
    panelNarrow: narrow,
    panelBounds: { min: minW, max: maxW },
    panelWidthKey: widthKey,
    setPanelResizing,
  } = useHeldValue(useDiagnoseLayout(), isOpen);
  // Home has no detail pane competing for width, so its history is always part
  // of the page. Only a focused run collapses history into a drawer when
  // the two-pane layout would become cramped.
  const persistentHistory = investigationHistoryIsPersistent({
    maximized,
    view: d.view,
    surfaceWidth,
  });
  // Opened again before it has left, the panel starts over, as it does once it
  // has gone: an open menu or a half-confirmed Apply doesn't carry over.
  const [opening, setOpening] = useState({ isOpen, count: 0 });
  if (opening.isOpen !== isOpen) {
    setOpening({ isOpen, count: opening.count + (isOpen ? 1 : 0) });
    if (isOpen) setHistoryOverlayOpen(false);
  }
  const historyOverlay = !persistentHistory && historyOverlayOpen;
  const { shouldRender: historyOverlayPresent, isOpen: historySlideOpen } =
    useAnimatedUnmount(historyOverlay);
  const dismissHistory = useCallback(() => {
    setHistoryOverlayOpen(false);
    historyButtonRef.current?.focus({ preventScroll: true });
  }, []);
  useEffect(() => {
    setHistoryOverlayOpen(false);
  }, [persistentHistory, maximized, d.view]);
  useEffect(() => {
    if (historyOverlay) {
      const target =
        historyRef.current?.querySelector<HTMLElement>(
          '[aria-current="true"]',
        ) ?? historyRef.current?.querySelector<HTMLElement>("button");
      (target ?? historyRef.current)?.focus({ preventScroll: true });
    }
  }, [historyOverlay]);
  const openEvidenceResource = useCallback(
    (ref: DiagnosisResourceRef) => {
      if (!onOpenResource) return;
      openInvestigationEvidenceResource(
        ref,
        onOpenResource,
        setMaximized,
        d.dismissForNavigation,
        narrow,
        d.activeRunId ?? undefined,
      );
    },
    [
      d.activeRunId,
      d.dismissForNavigation,
      narrow,
      onOpenResource,
      setMaximized,
    ],
  );
  const revealDestination = useCallback(
    () => revealInvestigationDestination(setMaximized, d.dismissForNavigation, narrow),
    [d.dismissForNavigation, narrow, setMaximized],
  );
  const openEvidenceTimeline = useCallback(
    (scope: InvestigationTimelineScope) => {
      if (!onOpenTimeline) return;
      revealInvestigationDestination(
        setMaximized,
        d.dismissForNavigation,
        narrow,
      );
      onOpenTimeline(scope);
    },
    [d.dismissForNavigation, narrow, onOpenTimeline, setMaximized],
  );

  const endResizeRef = useRef<(() => void) | null>(null);
  // A close during a drag ends it: no mouseup may come before the panel leaves.
  useLayoutEffect(() => () => endResizeRef.current?.(), [isOpen]);
  const startResize = (e: React.MouseEvent) => {
    e.preventDefault();
    endResizeRef.current?.();
    setPanelResizing(true);
    const zoom = document.body.currentCSSZoom ?? 1;
    const onMove = (m: MouseEvent) =>
      setWidth(() =>
        Math.min(maxW, Math.max(minW, (window.innerWidth - m.clientX) / zoom)),
      );
    const onUp = () => {
      endResizeRef.current = null;
      setPanelResizing(false);
      document.removeEventListener("mousemove", onMove);
      document.removeEventListener("mouseup", onUp);
      setWidth((w) => {
        try {
          localStorage.setItem(widthKey, String(w));
        } catch {
          /* storage disabled — width just won't persist */
        }
        return w;
      });
    };
    document.addEventListener("mousemove", onMove);
    document.addEventListener("mouseup", onUp);
    endResizeRef.current = onUp;
  };

  // Feature is eligible here but not runnable yet (no agent installed, or one
  // found that investigations couldn't start with): Home leads with the setup
  // notice instead of an empty list.
  const cloudHints = useCloudHintsEnabled();
  const setupPending =
    d.setupState === "needs-install" || d.setupState === "needs-restart";

  const exampleOpen = isExampleInvestigation(d.activeRunId);
  const activeRun = exampleOpen
    ? EXAMPLE_INVESTIGATION_RUN
    : (d.runs.find((r) => r.id === d.activeRunId) ?? null);
  const openExample = exampleInvestigationOffered({
    runs: d.runs,
    runsLoaded: d.runsLoaded,
    setupPending,
    needsConsent: d.needsConsent,
  })
    ? () => d.openRun(EXAMPLE_INVESTIGATION_ID)
    : undefined;
  // Consent replaces the detail pane even if goHome retained an older run id.
  // Header identity and actions must describe what is actually visible.
  const visibleRunDetail =
    d.needsConsent || d.startCapacity ? null : activeRun;
  // The investigation view knows when its agent session is quiet; the header
  // offers the hand-off only then.
  const [handoffAllowed, setHandoffAllowed] = useState(false);
  const handoffCommand = useContinueInAgentCommand(visibleRunDetail);
  // A focused run shows the agent it actually ran with; Home reflects the current pick.
  const activeAgentLabel = visibleRunDetail?.agent
    ? agentLabelFor(visibleRunDetail.agent)
    : d.agentLabel;
  const defaultHeaderConfig = {
    agent: d.selectedAgent,
    profile: d.hosted ? undefined : d.profile,
    model: d.model,
    effort: d.effort,
  };
  const genericConfigLine = buildConfigLine(defaultHeaderConfig);
  const focusedConfigLine = buildConfigLine(
    visibleRunDetail ?? defaultHeaderConfig,
  );
  const focusedTitle = visibleRunDetail
    ? formatInvestigationTitle(visibleRunDetail)
    : "AI investigations";
  const headerPresentation = investigationHeaderPresentation({
    view: d.view,
    maximized,
    hasVisibleRunDetail: !!visibleRunDetail,
  });
  const focusedRunMeta = visibleRunDetail
    ? {
        label: statusWord(visibleRunDetail.status).text,
        labelClass: statusWord(visibleRunDetail.status).cls,
        dateTime: visibleRunDetail.updatedAt,
        time: absoluteTime(
          new Date(visibleRunDetail.updatedAt).getTime(),
          Date.now(),
        ),
      }
    : undefined;

  // Absolute within the body frame: maximized fills it; docked is a right slot.
  // topInset clears the header (the frame spans the full column incl. the header).
  // A forced fill keeps the docked single-pane layout; only the frame grows.
  const positionStyle: React.CSSProperties =
    maximized || fullWidthForced
      ? { top: topInset, left: 0, right: 0, bottom: 0 }
      : { top: topInset, right: 0, bottom: 0, width, maxWidth: "100%" };

  // The detail pane (right side when expanded; the whole body when docked).
  // Keyed by run id so toggling Expand doesn't remount a focused run's view.
  const detail = d.needsConsent ? (
    <div className="flex-1 overflow-y-auto px-4 py-3">
      <div className={maximized ? "mx-auto max-w-3xl" : ""}>
        <ConsentCard
          agentName={d.agentLabel}
          agent={d.selectedAgent}
          profile={d.profile}
          copy={consentCopy}
          subject={consentSubject(d.pendingTarget)}
          onOpenSettings={openSettings ?? undefined}
          error={d.consentError}
          notice={signinNotice}
          approveBusy={consentActions.waiting}
          onApprove={consentActions.approve}
          onCancel={consentActions.cancel}
        />
      </div>
    </div>
  ) : d.startCapacity ? (
    // Before the focused run: the start the user just asked for is what this
    // pane is about, and a focused run's view would bury the way out.
    <InvestigationCapacityRecovery capacity={d.startCapacity} />
  ) : activeRun ? (
    <DialogHostOpenContext.Provider key={opening.count} value={isOpen}>
      <InvestigationView
        key={activeRun.id}
        run={activeRun}
        agentLabel={activeAgentLabel}
        maximized={maximized}
        // The example's resources are on a test cluster, not this one.
        onOpenResource={
          onOpenResource && !exampleOpen ? openEvidenceResource : undefined
        }
        onOpenTimeline={
          onOpenTimeline && !exampleOpen ? openEvidenceTimeline : undefined
        }
        onRevealDestination={revealDestination}
        example={exampleOpen}
        onCloseExample={exampleOpen ? d.goHome : undefined}
        onHandoffAllowedChange={setHandoffAllowed}
      />
    </DialogHostOpenContext.Provider>
  ) : d.activeRunId && !d.runsLoaded ? (
    // Deep-linked to a run before the list has ever loaded: show the load
    // state (the 4s poll retries while the panel is open) — never the generic
    // placeholder, and never a premature "no longer available".
    <div className="flex flex-1 items-center justify-center px-6 text-center text-sm text-theme-text-tertiary">
      {d.runsLoadFailed
        ? "Couldn't load investigations — retrying…"
        : "Loading investigations…"}
    </div>
  ) : d.activeRunId && d.runsLoaded ? (
    // A focused id that isn't in the loaded list — a deep link (?ai-run=…) to a
    // private/revoked/cleared/unknown run. The generic "select an
    // investigation" placeholder would read as a broken link.
    <div className="flex flex-1 flex-col items-center justify-center gap-3 px-6 text-center">
      <p className="text-sm text-theme-text-secondary">
        {unavailableInvestigationMessage(embedded === true)}
      </p>
      <button
        onClick={d.goHome}
        className="rounded-lg border border-theme-border px-3 py-1.5 text-sm text-theme-text-secondary hover:bg-theme-hover"
      >
        View investigations
      </button>
    </div>
  ) : d.startError ? (
    <div className="flex flex-1 flex-col items-center justify-center gap-3 px-6 text-center">
      <p className="text-sm text-theme-text-secondary">{d.startError}</p>
      <div className="flex flex-wrap items-center justify-center gap-2">
        <InvestigationRefusalAction refusal={d.startRefusal} />
        {d.questionDraft?.text && (
          <button
            onClick={d.openHome}
            className="rounded-lg border border-theme-border px-3 py-1.5 text-sm text-theme-text-secondary hover:bg-theme-hover"
          >
            Back to your question
          </button>
        )}
        <button
          onClick={d.dismissError}
          className="rounded-lg border border-theme-border px-3 py-1.5 text-sm text-theme-text-secondary hover:bg-theme-hover"
        >
          Dismiss
        </button>
      </div>
    </div>
  ) : setupPending ? (
    <div className="flex-1 overflow-y-auto">
      <AgentSetupNotice
        setupState={d.setupState}
        cloudOption={cloudHints ? <AgentSetupCloudRow /> : undefined}
        cliOverride={d.cliOverride}
        checkingAgents={d.checkingAgents}
        agentsCheckFailed={d.agentsCheckFailed}
        recheckAgents={d.recheckAgents}
        onOpenExample={openExample}
      />
    </div>
  ) : (
    <div className="flex flex-1 items-center justify-center px-6 text-center text-sm text-theme-text-tertiary">
      Select an investigation, or open a resource and click Investigate.
    </div>
  );
  const home = d.needsConsent ? (
    <div className="mx-auto w-full max-w-3xl px-4 py-8 sm:px-6">
      <ConsentCard
        agentName={d.agentLabel}
        agent={d.selectedAgent}
        profile={d.profile}
        copy={consentCopy}
        subject={consentSubject(d.pendingTarget)}
        onOpenSettings={openSettings ?? undefined}
        error={d.consentError}
        notice={signinNotice}
        approveBusy={consentActions.waiting}
        onApprove={consentActions.approve}
        onCancel={consentActions.cancel}
      />
    </div>
  ) : setupPending ? (
    <div className="mx-auto w-full max-w-3xl px-4 py-8 sm:px-6">
      <AgentSetupNotice
        setupState={d.setupState}
        cloudOption={cloudHints ? <AgentSetupCloudRow /> : undefined}
        cliOverride={d.cliOverride}
        checkingAgents={d.checkingAgents}
        agentsCheckFailed={d.agentsCheckFailed}
        recheckAgents={d.recheckAgents}
        onOpenExample={openExample}
      />
    </div>
  ) : (
    <InvestigationHome
      agentLabel={d.agentLabel}
      questions={d.targetQuestions}
      requireResource={d.targetQuestions && !d.questions}
      onOpenExample={openExample}
      onBrowseIssues={
        d.targetQuestions || (d.runsLoaded && d.runs.length === 0)
          ? onBrowseIssues
          : undefined
      }
    />
  );

  const showHistory = !setupPending || d.runs.length > 0;
  const historyVisible =
    showHistory &&
    (persistentHistory
      ? d.view === "home" || !historyCollapsed
      : historyOverlay);

  // Capture the opener before child layout effects can move focus, so closing
  // the docked panel restores focus cleanly instead of dropping it to body.
  const openerRef = useRef<HTMLElement | null>(
    typeof document !== "undefined" &&
      document.activeElement instanceof HTMLElement
      ? document.activeElement
      : null,
  );
  const maximizedRef = useRef(maximized);

  // Reopened on its way out: the panel is already mounted, so the opener is
  // whatever has focus now. On mount, a child may have moved focus inside.
  useLayoutEffect(() => {
    const active = document.activeElement;
    if (
      isOpen &&
      active instanceof HTMLElement &&
      !surfaceRef.current?.contains(active)
    ) {
      openerRef.current = active;
    }
  }, [isOpen]);

  useLayoutEffect(() => {
    maximizedRef.current = maximized;
    if (!isOpen || maximized) return;
    const surface = surfaceRef.current;
    if (surface && !surface.contains(document.activeElement)) {
      surface.focus({ preventScroll: true });
    }
  }, [isOpen, maximized]);

  // Focus goes back when the panel closes, not after it has slid out. That has
  // to be an effect of its own: React restores focus after a commit's DOM
  // changes, which would undo it in the cleanup of one. The cleanup covers a
  // host that unmounts the panel at once.
  const restoreFocus = useCallback((surface: HTMLElement | null) => {
    const opener = openerRef.current;
    if (maximizedRef.current) return;
    if (opener?.isConnected && surface?.contains(document.activeElement)) {
      opener.focus({ preventScroll: true });
    }
  }, []);
  useLayoutEffect(() => {
    if (!isOpen) restoreFocus(surfaceRef.current);
  }, [isOpen, restoreFocus]);
  useLayoutEffect(() => {
    const surface = surfaceRef.current;
    return () => restoreFocus(surface);
  }, [restoreFocus]);

  useLayoutEffect(() => {
    if (
      !historyVisible &&
      historyRef.current?.contains(document.activeElement)
    ) {
      historyButtonRef.current?.focus({ preventScroll: true });
    }
  }, [historyVisible]);

  return (
    <div
      ref={surfaceRef}
      tabIndex={-1}
      inert={!isOpen}
      role="dialog"
      aria-label="AI investigations"
      onKeyDownCapture={(event) => {
        if (historyOverlay && event.key === "Escape") {
          event.preventDefault();
          event.stopPropagation();
          dismissHistory();
        }
      }}
      // Bubble phase, so a menu or picker inside the panel that consumes its
      // own Escape keeps the panel open. React also bubbles events from
      // portaled children (dialogs), which the DOM check leaves to them. The
      // maximized surface is the workspace page, where close() navigates away.
      onKeyDown={(event) => {
        if (
          event.key !== "Escape" ||
          event.defaultPrevented ||
          event.nativeEvent.isComposing ||
          maximized ||
          !surfaceRef.current?.contains(event.target as Node)
        )
          return;
        event.preventDefault();
        event.stopPropagation();
        d.close();
      }}
      className={`${DIAGNOSE_SURFACE_FRAME_CLASS} ${TRANSITION_SIDE_PANEL} ${isOpen ? "" : "pointer-events-none translate-x-full shadow-none!"} focus:outline-none`}
      style={positionStyle}
    >
      {!maximized && !narrow && (
        <div
          onMouseDown={startResize}
          className="absolute left-0 top-0 z-10 h-full w-1.5 cursor-ew-resize bg-theme-border/40 transition-colors hover:bg-accent/50"
          role="separator"
          aria-orientation="vertical"
          aria-label="Resize panel"
        />
      )}

      {/* Header */}
      <div className="relative z-30 flex items-center justify-between gap-3 border-b border-theme-border bg-theme-surface px-4 py-2.5">
        <div className="flex min-w-0 flex-1 items-center gap-2">
          {showHistory && (d.view !== "home" || !persistentHistory) ? (
            <Tooltip
              content={
                historyVisible
                  ? "Hide investigation history"
                  : "Show investigation history"
              }
              position="bottom"
              className="pointer-events-none"
            >
              <button
                ref={historyButtonRef}
                type="button"
                aria-label="Investigations"
                aria-expanded={historyVisible}
                aria-controls="investigation-history"
                onClick={() =>
                  persistentHistory
                    ? setHistoryCollapsed((value) => !value)
                    : historyOverlay
                      ? dismissHistory()
                      : setHistoryOverlayOpen(true)
                }
                className="flex h-8 w-8 shrink-0 items-center justify-center rounded-md text-theme-text-secondary hover:bg-theme-hover focus-visible:ring-2 focus-visible:ring-accent"
              >
                <PanelLeftOpen className="h-4 w-4" />
              </button>
            </Tooltip>
          ) : (
            <span className="flex h-8 w-8 shrink-0 items-center justify-center">
              <Sparkles className="h-4 w-4 text-accent" />
            </span>
          )}
          <div className="min-w-0 flex-1">
            {headerPresentation.genericIdentityClass !== null && (
              <DiagnoseHeaderIdentity
                className={headerPresentation.genericIdentityClass}
                title="AI investigations"
                configLine={genericConfigLine}
                onOpenSettings={openSettings}
              />
            )}
            {headerPresentation.detailIdentityClass !== null && (
              <DiagnoseHeaderIdentity
                className={headerPresentation.detailIdentityClass}
                title={focusedTitle}
                configLine={focusedConfigLine}
                runMeta={focusedRunMeta}
                onOpenSettings={openSettings}
              />
            )}
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-1">
          {activeRun &&
            visibleRunDetail &&
            !exampleOpen &&
            canRerunInvestigation(d.view, activeRun, d.needsConsent) && (
              <Tooltip
                content="Re-run this investigation from scratch"
                position="bottom"
              >
                <button
                  onClick={() => d.openInvestigation(rerunOpening(activeRun))}
                  className="rounded-md p-1 text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary"
                  aria-label="Re-run this investigation from scratch"
                >
                  <RotateCcw className="h-4 w-4" />
                </button>
              </Tooltip>
            )}
          {visibleRunDetail &&
            !exampleOpen &&
            headerPresentation.runActionsClass !== null && (
            <DialogHostOpenContext.Provider key={opening.count} value={isOpen}>
              <div
                className={`items-center gap-1 ${headerPresentation.runActionsClass || "flex"}`}
              >
                {renderRunActions?.({
                  run: visibleRunDetail,
                  onRunUpdated: d.updateRunSummary,
                })}
                {handoffAllowed && handoffCommand && (
                  <ContinueInAgentButton
                    run={visibleRunDetail}
                    command={handoffCommand}
                  />
                )}
              </div>
            </DialogHostOpenContext.Provider>
          )}
          {!fullWidthForced && (!maximized || d.canRestoreWorkspace) && (
            <Tooltip
              content={maximized ? "Restore" : "Expand"}
              position="bottom"
            >
              <button
                onClick={
                  maximized
                    ? d.restoreWorkspace
                    : (onOpenWorkspace ??
                      (() => d.openWorkspace(d.activeRunId)))
                }
                className="rounded-md p-1 text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary"
                aria-label={maximized ? "Restore" : "Expand"}
              >
                {maximized ? (
                  <Minimize2 className="h-4 w-4" />
                ) : (
                  <Maximize2 className="h-4 w-4" />
                )}
              </button>
            </Tooltip>
          )}
          <Tooltip content="Close" position="bottom">
            <button
              onClick={d.close}
              className="rounded-md p-1 text-theme-text-tertiary hover:bg-theme-hover hover:text-theme-text-primary"
              aria-label="Close"
            >
              <X className="h-4 w-4" />
            </button>
          </Tooltip>
        </div>
      </div>

      {/* Body. The detail wrapper keeps a stable position + key across both
          layouts so toggling Expand doesn't remount a live InvestigationView
          (which would discard its transcript and re-run the agent). The aside
          only appears when expanded; keys keep the detail node identity-stable
          as it comes and goes. */}
      <div className="relative flex min-h-0 flex-1">
        {!persistentHistory && historyOverlayPresent && (
          <div
            aria-hidden="true"
            onClick={dismissHistory}
            className={`absolute inset-0 z-10 bg-black/20 ${TRANSITION_BACKDROP} motion-reduce:transition-none ${historySlideOpen ? "opacity-100" : "opacity-0"} ${historyOverlay ? "" : "pointer-events-none"}`}
            style={overlayTransitionStyle(historySlideOpen, "drawer")}
          />
        )}
        {showHistory && (
          <aside
            key="recent"
            ref={historyRef}
            tabIndex={-1}
            aria-label="Investigation history"
            aria-hidden={!historyVisible}
            inert={!historyVisible}
            id="investigation-history"
            className={`${historyVisible || (!persistentHistory && historyOverlayPresent) ? "block" : "hidden"} ${persistentHistory ? "" : `absolute inset-y-0 left-0 z-20 max-w-[calc(100%-2rem)] ${TRANSITION_DRAWER} motion-reduce:transition-none ${historySlideOpen ? "translate-x-0 opacity-100" : "-translate-x-full opacity-0"}`} w-72 shrink-0 overflow-y-auto border-r border-theme-border bg-theme-surface px-3 py-3 outline-none`}
          >
            <RecentList
              currentContext={currentContext}
              agentLabel={d.agentLabel}
              runs={d.runs}
              selectedId={d.activeRunId}
              onSelect={(id) => {
                d.openRun(id);
                if (historyOverlay) dismissHistory();
              }}
              historyDegraded={d.historyDegraded}
              loaded={d.runsLoaded}
              loadFailed={d.runsLoadFailed}
              onRetry={d.refreshRuns}
              questions={d.targetQuestions}
              // Beside Home on the full page, Home already offers it.
              onOpenExample={
                persistentHistory || exampleOpen || !openExample
                  ? undefined
                  : () => {
                      openExample();
                      dismissHistory();
                    }
              }
            />
          </aside>
        )}
        {d.view === "home" ? (
          <div
            key="home"
            inert={historyOverlay}
            className="flex-1 overflow-y-auto overflow-x-hidden"
          >
            {home}
          </div>
        ) : (
          <div
            key="main"
            inert={historyOverlay}
            className="flex min-h-0 min-w-0 flex-1 flex-col"
          >
            {detail}
          </div>
        )}
      </div>
    </div>
  );
}
