// Slot-based injection of a resource-level "Investigate" action, and of the
// consent card's trust copy.
//
// Lets an embedding host (e.g. Radar Hub) inject an "Investigate with AI" button
// into every resource detail action bar — without forking WorkloadView or the
// shared ResourceActionsBar. The host returns whatever node should render in
// the action bar's right-aligned universal-actions area, given the resource
// context.
//
// Default (no provider): Radar renders no Investigate button — OSS stays
// agent-free.
import { createContext, useContext, useMemo } from "react";
import type { ReactNode } from "react";
import type { InvestigationRefusal, RunSummary } from "../api/diagnose";

/** Optional host controls beside shared run actions. Return a component element
 * if hooks are needed: this callback is invoked conditionally. Call onRunUpdated
 * after a mutation to refresh the shared run summary. */
export type RenderInvestigationRunActions = (props: {
  run: RunSummary;
  onRunUpdated: (run: RunSummary) => void;
}) => ReactNode;

/** Content after a run's assessment, evidence, and next steps. To open a
 * linked item, call revealInFindings once when that exact element is mounted.
 * Give the element a tabIndex of -1 so keyboard focus follows the link. */
export type RenderInvestigationFindingsFooter = (props: {
  run: RunSummary;
  revealInFindings: (element: HTMLElement) => void;
  /** Reveals a unique recorded read in Findings or its original Activity entry.
   * Missing or ambiguous evidence has no link. */
  evidenceLink: (evidenceRef: string) => (() => void) | undefined;
  /** Returns to the current assessment, when the transcript contains one. */
  viewAssessment?: () => void;
  /** Opens Activity and focuses its editable follow-up input, when available. */
  askQuestion?: () => void;
}) => ReactNode;

/** Host action beside a refused start or follow-up, e.g. Radar Cloud's
 * "Upgrade" when an organization has used its investigations. Called only for
 * refusals that carry a code, reason or action; return null to show none. */
export type RenderInvestigationRefusalAction = (
  refusal: InvestigationRefusal,
) => ReactNode;

/** Render prop for the resource-level Investigate action. */
export type RenderDiagnoseAction = (ctx: {
  /** Kubernetes Kind when loaded or discovered; otherwise its API resource name. */
  kind: string;
  /** Kubernetes API group; empty means core. */
  group?: string;
  namespace: string;
  name: string;
  /** Coarse health of the resource (from its status badge), so the entry point can
   *  adapt: an urgent "Investigate" on a problem vs. a quiet "ask AI" when fine/unknown. */
  health?: "problem" | "healthy" | "unknown";
  /** The object's metadata.creationTimestamp, when loaded. An investigation
   *  that started before it was of an earlier object with the same name. */
  createdAt?: string;
}) => ReactNode;

/**
 * Trust copy for the first-run consent card.
 *
 * The card makes concrete, checkable claims about *where* the agent runs,
 * *whose* model account it bills, and *where* the transcript is stored. Those
 * claims are only true of OSS's bring-your-own-local-CLI agent. A host that
 * runs the agent anywhere else (Radar Cloud runs it as a sandboxed Job under a
 * managed key) MUST supply its own copy — shipping OSS's over a different data
 * flow states the opposite of what happens.
 *
 * Radar owns the card's chrome (icon, layout, Approve/Cancel) either way; a
 * host only replaces the claims.
 */
export type DiagnoseConsentCopy = {
  title: string;
  body: ReactNode;
  /** Detail list under the body; each entry is rendered as its own "•" row. */
  bullets?: ReactNode[];
  /** Label for the settings link. `null` hides it — for hosts with one fixed
   *  agent and no execution-profile choice, where it would open an empty dialog. */
  settingsLabel?: string | null;
  approveLabel?: string;
};

// One context for the whole customization seam — the values are host config
// set once at mount, so per-value re-render isolation buys nothing.
export interface DiagnoseCustomization {
  renderAction: RenderDiagnoseAction | undefined;
  renderRunActions?: RenderInvestigationRunActions;
  renderFindingsFooter?: RenderInvestigationFindingsFooter;
  /** Set only by a host whose backend serves the original-issue read. Without
   *  it Findings neither requests that read nor gates Apply on its result. */
  originalIssueRecovery?: boolean;
  renderRefusalAction?: RenderInvestigationRefusalAction;
  consentCopy: DiagnoseConsentCopy | undefined;
  // undefined = default (CustomEvent → Radar's own Settings dialog);
  // null = hide the settings affordances.
  onOpenSettings: (() => void) | null | undefined;
}

const DEFAULTS: DiagnoseCustomization = {
  renderAction: undefined,
  consentCopy: undefined,
  onOpenSettings: undefined,
};

const DiagnoseCustomizationContext =
  createContext<DiagnoseCustomization>(DEFAULTS);

export function DiagnoseCustomizationProvider({
  value,
  consentCopy,
  renderRunActions,
  renderFindingsFooter,
  originalIssueRecovery,
  renderRefusalAction,
  onOpenSettings,
  children,
}: {
  value: RenderDiagnoseAction | undefined;
  consentCopy?: DiagnoseConsentCopy;
  renderRunActions?: RenderInvestigationRunActions;
  renderFindingsFooter?: RenderInvestigationFindingsFooter;
  originalIssueRecovery?: boolean;
  renderRefusalAction?: RenderInvestigationRefusalAction;
  /** Where "AI settings" affordances lead. Omit for Radar's own Settings
   *  dialog; pass `null` to hide them. */
  onOpenSettings?: (() => void) | null;
  children: ReactNode;
}) {
  const ctx = useMemo(
    () => ({ renderAction: value, consentCopy, onOpenSettings, renderRunActions, renderFindingsFooter, originalIssueRecovery, renderRefusalAction }),
    [value, consentCopy, onOpenSettings, renderRunActions, renderFindingsFooter, originalIssueRecovery, renderRefusalAction],
  );
  return (
    <DiagnoseCustomizationContext.Provider value={ctx}>
      {children}
    </DiagnoseCustomizationContext.Provider>
  );
}

export function useDiagnoseCustomization(): DiagnoseCustomization {
  return useContext(DiagnoseCustomizationContext);
}
