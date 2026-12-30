// Top-level React component for Radar's web UI.
//
// This is the entrypoint the `@skyhook-io/radar-app` library publishes.
// It's also rendered by Radar's own binary via web/src/main.tsx — so
// Radar standalone and Radar-embedded-in-another-app (e.g., Radar Hub)
// share exactly one code path.
//
// Config model:
//   - apiBase  — base URL for REST/SSE/WS. Default '/api' (same-origin,
//                Radar's own binary). Hub passes a cluster-scoped URL
//                like '/c/abc/api' or 'https://api.radarhq.io/c/abc/api'.
//   - basename — router basename. Default '' (mounted at root). Hub
//                passes '/c/abc' when embedding, so Radar's internal
//                paths (/topology, /resources/...) resolve correctly.
//
// Both are applied before any children render so downstream code that
// reads config synchronously (e.g. URL construction inside fetchJSON)
// sees the host's values.
import React from "react";
import { BrowserRouter, MemoryRouter } from "react-router-dom";
import {
  QueryClient,
  QueryClientProvider,
  MutationCache,
  QueryCache,
} from "@tanstack/react-query";

import App from "./App";
import { ThemeProvider } from "./context/ThemeContext";
import {
  ToastProvider,
  showApiError,
  showApiSuccess,
} from "./components/ui/Toast";
import { setApiBase, setBasename } from "./api/config";
import { shouldRetryRadarQuery } from "./api/radarFeatures";
import { GitOpsActionError, isShownInline } from "./api/httpErrors";
import { RegisteredClusterContext, RemoteManagerViewContext } from "@skyhook-io/k8s-ui";
import { RemoteManagerSlot } from "./components/gitops/RemoteManagers";
import { NavCustomizationProvider } from "./context/NavCustomization";
import { FilterLocationBridge } from "./filter/FilterLocationBridge";
import type { NavCustomization } from "./context/NavCustomization";
import { RadarUpgradeHostProvider } from "./context/RadarUpgradeHost";
import type {
  RadarUpgradeHost,
  RadarUpgradeRequest,
} from "./context/RadarUpgradeHost";
import type { ClusterLoadState } from "./types/clusterLoadState";
import { TimelineSourceProvider } from "./context/TimelineSource";
import type { TimelineSourceConfig } from "./api/timelineSource";
import { TimelineRetentionNoteProvider } from "./context/TimelineCustomization";
import { DiagnoseCustomizationProvider } from "./context/DiagnoseCustomization";
import type {
  RenderDiagnoseAction,
  RenderInvestigationRunActions,
  RenderInvestigationFindingsFooter,
  RenderInvestigationRefusalAction,
  DiagnoseConsentCopy,
} from "./context/DiagnoseCustomization";
import { defaultDiagnoseAction } from "./components/diagnose/LocalDiagnoseAction";
import { DiagnoseProvider } from "./components/diagnose/DiagnoseContext";

// Declare the shape of mutation meta here — inlined rather than in a
// separate side-effect-only module so consumers that tree-shake aggressively
// (package.json sets sideEffects: ["*.css"]) can't drop the augmentation.
// Any consumer that imports RadarApp will pull in this declaration.
declare module "@tanstack/react-query" {
  interface Register {
    mutationMeta: {
      errorMessage?: string;
      successMessage?: string;
      successDetail?: string;
    };
  }
}

export interface RadarAppProps {
  /** API base URL (REST + SSE + WS). Defaults to '/api' (same-origin). */
  apiBase?: string;
  /**
   * The version of the Radar behind `apiBase`, as the host knows it (Radar
   * Cloud: the cluster's `radar_version`). Radar prefers that Radar's own
   * /version-check answer and uses this only until it arrives or when it
   * fails, to decide up front that a feature needs a newer Radar instead of
   * probing for it.
   */
  radarVersion?: string;
  /**
   * Called when the user asks to upgrade from an inline "needs a newer Radar"
   * note next to a feature the connected Radar is too old to serve. The host
   * runs its own upgrade flow (Radar Cloud: one-click for owners, "ask an
   * owner" otherwise). Omitted → the note links to the upgrade instructions.
   */
  onRequestRadarUpgrade?: (request: RadarUpgradeRequest) => void;
  /** React Router basename. Defaults to '' (mounted at root). */
  basename?: string;
  /**
   * Router strategy:
   *   - 'browser' (default): BrowserRouter — URL bar reflects all navigation.
   *     Use when Radar owns routing. Library consumers should mount RadarApp
   *     above their own router (or replace the host's router with this one)
   *     and pass `basename` — React Router forbids nesting routers.
   *   - 'memory': MemoryRouter — URL bar does NOT change as Radar navigates.
   *     Escape hatch for tests and for host apps that can't restructure
   *     around a single top-level BrowserRouter.
   */
  router?: "browser" | "memory";
  /**
   * Optional QueryClient override. When consuming Radar inside another app
   * that already has a QueryClientProvider higher in the tree, you may
   * prefer to share its client rather than nest two providers.
   */
  queryClient?: QueryClient;
  /** Embedded layout and host navigation hooks for Radar Hub. */
  navSlots?: NavCustomization;
  /**
   * Whether Radar may set the browser tab title (`document.title`) per view.
   * Defaults to OFF: embedders keep title ownership without opting out. The
   * standalone binary opts in (`web/src/main.tsx` renders
   * `<RadarApp manageDocumentTitle />`), and any full-page embed that wants
   * Radar's per-view titles can do the same.
   */
  manageDocumentTitle?: boolean;
  /**
   * Trailing string appended after the per-view label (only when
   * `manageDocumentTitle` is on). It's the *full* suffix including any
   * separator, so a host can rebrand (`' — My Cloud'`) or drop it (`''`).
   * Defaults to `' · Radar'`.
   */
  documentTitleSuffix?: string;
  /**
   * Injects a resource-level "Investigate" action (e.g. an "Investigate with AI"
   * button) into every resource detail action bar's right-aligned universal
   * actions. The host returns the node to render given the resource context.
   * Standalone Radar omits this and renders no Investigate button — OSS stays
   * agent-free. See ./context/DiagnoseCustomization for the render-prop shape.
   */
  renderDiagnoseAction?: RenderDiagnoseAction;
  /** Host-owned controls for the focused investigation; absent in standalone Radar. */
  renderInvestigationRunActions?: RenderInvestigationRunActions;
  /** Host content at the end of the current investigation's Findings pane. */
  renderInvestigationFindingsFooter?: RenderInvestigationFindingsFooter;
  /** Whether the host serves the original-issue investigation read. Off unless set; standalone Radar sets it. */
  originalIssueRecovery?: boolean;
  /** Host action beside a refused investigation start or follow-up, e.g. Radar
   *  Cloud's "Upgrade" when the organization has used its investigations.
   *  Absent in standalone Radar, whose backend sends no refusal details. */
  renderInvestigationRefusalAction?: RenderInvestigationRefusalAction;
  /**
   * Replaces the first-run consent card's trust copy. REQUIRED of any host whose
   * backend runs the agent somewhere other than the user's own machine — the
   * default copy states the agent runs locally, under the user's own model
   * account, with transcripts kept on their disk, and none of that is true of a
   * hosted runner. Radar keeps the card's chrome and the Approve/Cancel flow; a
   * host only supplies the claims. See ./context/DiagnoseCustomization.
   */
  diagnoseConsent?: DiagnoseConsentCopy;
  /**
   * Initial route for `router: 'memory'` (ignored for 'browser'). Lets a host
   * deep-link a specific view (e.g. '/topology') without owning the URL bar —
   * used with `navSlots.embedded: true` to render a single per-cluster view
   * chromeless under the host's own chrome (Radar Hub's per-cluster destinations).
   */
  initialPath?: string;
  /**
   * Reports cluster-data warmup after the main connection is usable. Embedders
   * with their own chrome (Radar Hub) can render this in their topbar while
   * Radar runs with `navSlots.embedded: true`.
   */
  onClusterLoadStateChange?: (state: ClusterLoadState) => void;
  /**
   * Called after a focused investigation has been resolved by the server.
   * Embedders whose chrome lives outside RadarApp's router can use this as a
   * navigation hint without treating an unverified URL id as durable state.
   */
  onInvestigationFocus?: (runID: string) => void;
  /**
   * Selects the store backing the event timeline. Omit for the local event
   * store the Radar binary keeps (default, standalone behavior). Set
   * `{ mode: 'retained' }` when embedding behind a proxy that serves a
   * longer-horizon history at `{apiBase}/timeline/events` +
   * `{apiBase}/timeline/overview`; `maxRangeDays` caps how far back the
   * 'all' range reaches. Generic extension point — the backend that answers
   * the retained endpoints is the host's concern.
   *
   * Changing `mode` between renders remounts the timeline view (the local and
   * retained sources expose different `useEvents` hooks; remounting avoids a
   * React hook-order violation). Set it once at mount when possible.
   */
  timelineSource?: TimelineSourceConfig;
  /**
   * A note shown above the timeline and the Applications history, saying how
   * far back history goes. Omitted → no note. Set it only when the timeline server
   * actually limits history, or the note misstates what is shown.
   */
  timelineRetentionNote?: React.ReactNode;
}

// Default QueryClient with the same shape Radar's standalone binary uses.
// Extracted so both standalone + library consumers get identical
// toast-on-error / toast-on-success behavior.
export function makeDefaultQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        refetchOnWindowFocus: false,
        retry: shouldRetryRadarQuery,
      },
    },
    mutationCache: new MutationCache({
      onError: (error, _variables, _context, mutation) => {
        const message = mutation.options.meta?.errorMessage;
        if (message && !isShownInline(error)) {
          if (error instanceof GitOpsActionError) {
            showApiError(message, error.notificationDetail, error.rawDetail);
          } else {
            showApiError(message, (error as Error).message);
          }
        }
      },
      onSuccess: (_data, _variables, _context, mutation) => {
        const message = mutation.options.meta?.successMessage;
        if (message)
          showApiSuccess(message, mutation.options.meta?.successDetail);
      },
    }),
    queryCache: new QueryCache({
      onError: (error, query) => {
        if (query.state.data !== undefined) {
          console.warn(
            "[Background sync failed]",
            query.queryKey,
            (error as Error).message,
          );
        }
      },
    }),
  });
}

export function RadarApp({
  apiBase,
  radarVersion,
  onRequestRadarUpgrade,
  basename,
  router = "browser",
  queryClient,
  navSlots,
  manageDocumentTitle = false,
  documentTitleSuffix,
  renderDiagnoseAction,
  renderInvestigationRunActions,
  renderInvestigationFindingsFooter,
  originalIssueRecovery,
  renderInvestigationRefusalAction,
  diagnoseConsent,
  initialPath,
  onClusterLoadStateChange,
  onInvestigationFocus,
  timelineSource,
  timelineRetentionNote,
}: RadarAppProps): React.ReactElement {
  // Apply runtime config during render so module-level singletons are set
  // before children construct URLs. getApiBase() / getAuthHeaders() /
  // getCredentialsMode() are read on every fetch, SSE connect, and WS
  // connect — so later calls to setApiBase() also take effect, but there's
  // no subscription so React won't re-render on change. Host apps should
  // pass props rather than mutate via setters after mount.
  if (apiBase !== undefined) setApiBase(apiBase);
  if (basename !== undefined) setBasename(basename);

  // Memo so we don't recreate the QueryClient on every render when the
  // consumer didn't pass one.
  const client = React.useMemo(
    () => queryClient ?? makeDefaultQueryClient(),
    [queryClient],
  );

  const upgradeHost = React.useMemo<RadarUpgradeHost>(
    () => ({ radarVersion, onRequestRadarUpgrade }),
    [radarVersion, onRequestRadarUpgrade],
  );

  const inner = (
    <ThemeProvider>
      <QueryClientProvider client={client}>
        <ToastProvider>
          <NavCustomizationProvider value={navSlots}>
            <RadarUpgradeHostProvider value={upgradeHost}>
              <FilterLocationBridge>
                <TimelineSourceProvider config={timelineSource}>
                  <TimelineRetentionNoteProvider value={timelineRetentionNote}>
                    <DiagnoseCustomizationProvider
                      value={renderDiagnoseAction ?? defaultDiagnoseAction}
                      consentCopy={diagnoseConsent}
                      renderRunActions={renderInvestigationRunActions}
                      renderFindingsFooter={renderInvestigationFindingsFooter}
                      originalIssueRecovery={originalIssueRecovery}
                      renderRefusalAction={renderInvestigationRefusalAction}
                    >
                      <DiagnoseProvider
                        browserURLState={router !== "memory"}
                        forceRouterURLState={router === "memory"}
                        onFocusedRun={onInvestigationFocus}
                      >
                        <RemoteManagerViewContext.Provider value={navSlots?.remoteManagers ? RemoteManagerSlot : null}>
                          <RegisteredClusterContext.Provider value={navSlots?.registeredCluster ?? null}>
                            <App
                              manageDocumentTitle={manageDocumentTitle}
                              documentTitleSuffix={documentTitleSuffix}
                              onClusterLoadStateChange={onClusterLoadStateChange}
                            />
                          </RegisteredClusterContext.Provider>
                        </RemoteManagerViewContext.Provider>
                      </DiagnoseProvider>
                    </DiagnoseCustomizationProvider>
                  </TimelineRetentionNoteProvider>
                </TimelineSourceProvider>
              </FilterLocationBridge>
            </RadarUpgradeHostProvider>
          </NavCustomizationProvider>
        </ToastProvider>
      </QueryClientProvider>
    </ThemeProvider>
  );

  if (router === "memory") {
    return (
      <MemoryRouter initialEntries={[initialPath || "/"]}>{inner}</MemoryRouter>
    );
  }

  return (
    <BrowserRouter basename={basename || undefined}>{inner}</BrowserRouter>
  );
}

export default RadarApp;
