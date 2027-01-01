// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { focusManager, QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { DiagnoseStreamEvent, RunSummary, SubscribeHandlers } from "../../api/diagnose";
import { setApiBase } from "../../api/config";
import { DiagnoseCustomizationProvider } from "../../context/DiagnoseCustomization";
import { InvestigationView } from "./InvestigationView";
import transcript from "./exampleInvestigation.events.json";
import { OriginalIssueStatus, useOriginalIssueStatus } from "./OriginalIssueStatus";

let stream: SubscribeHandlers;
const diagnosisEvents = transcript as unknown as DiagnoseStreamEvent[];
vi.mock("../../api/diagnose", async (original) => ({
  ...(await original<typeof import("../../api/diagnose")>()),
  subscribeRun: (_id: string, handlers: SubscribeHandlers) => {
    stream = handlers;
    queueMicrotask(() => {
      handlers.onReplayStart?.();
      for (const [index, event] of diagnosisEvents.entries()) {
        handlers.onEvent(event, index + 1);
      }
      handlers.onEvent({ type: "replay_complete" });
    });
    return () => {};
  },
}));
vi.mock("./DiagnoseContext", () => ({
  useDiagnose: () => ({ agents: [{ name: "claude", apply: true }], refreshRuns: vi.fn() }),
}));
vi.mock("../../context/ThemeContext", () => ({
  useTheme: () => ({ theme: "light" }),
}));
vi.mock("../ui/Tooltip", () => ({
  Tooltip: ({ children }: { children: React.ReactNode }) => children,
}));

describe("original investigation issue", () => {
  const run: RunSummary = {
    id: "run-1", issueId: "issue-1", kind: "Deployment", group: "apps", namespace: "shop", name: "checkout",
    status: "done", context: "dev", createdAt: "2026-12-09T15:00:00Z", updatedAt: "2026-12-09T15:00:10Z",
  };
  const active = { status: "active", reason: "detected", category: "unschedulable", checkedAt: "2026-12-09T15:01:00Z" };
  const fetch = vi.fn();
  let root: Root;
  let host: HTMLDivElement;
  let client: QueryClient;

  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    vi.stubGlobal("fetch", fetch);
    fetch.mockReset();
    focusManager.setFocused(true);
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });

  afterEach(() => {
    act(() => root.unmount());
    client.clear();
    host.remove();
    focusManager.setFocused(undefined);
    setApiBase("/api");
    vi.unstubAllGlobals();
  });

  async function render(onOpenResource = vi.fn()) {
    function TestIssueStatus() {
      const query = useOriginalIssueStatus(run.id, true);
      return <OriginalIssueStatus run={run} query={query} onOpenResource={onOpenResource} />;
    }
    await act(async () => root.render(
      <QueryClientProvider client={client}>
        <TestIssueStatus />
      </QueryClientProvider>,
    ));
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 10)); });
  }

  async function refresh() {
    await act(async () => { await client.invalidateQueries({ queryKey: ["original-issue"] }); });
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 10)); });
  }

  function stubLayout() {
    vi.stubGlobal("ResizeObserver", class {
      observe() {}
      unobserve() {}
      disconnect() {}
    });
    vi.stubGlobal("matchMedia", () => ({
      matches: true,
      addEventListener() {},
      removeEventListener() {},
    }));
  }

  async function mountFindings(originalIssueRecovery?: boolean) {
    await act(async () => root.render(
      <QueryClientProvider client={client}>
        <MemoryRouter>
          <DiagnoseCustomizationProvider value={undefined} originalIssueRecovery={originalIssueRecovery}>
            <InvestigationView run={{ ...run, agent: "claude", canContinue: true }} agentLabel="Claude" maximized />
          </DiagnoseCustomizationProvider>
        </MemoryRouter>
      </QueryClientProvider>,
    ));
    const findings = host.querySelector("[data-investigation-findings-scroll]")!;
    const apply = () => [...findings.querySelectorAll("button")]
      .find((button) => /^Apply/.test(button.textContent?.trim() ?? ""));
    return { findings, apply };
  }

  const originalIssueRequests = () =>
    fetch.mock.calls.filter(([url]) => String(url).endsWith("/original-issue"));

  it.each(["/api", "/c/test-cluster/api"])("follows the same result on %s", async base => {
    setApiBase(base);
    fetch.mockResolvedValueOnce(Response.json(active))
      .mockResolvedValueOnce(Response.json({ ...active, status: "cleared", reason: "healthy_target", evidence: "All 2 pods are scheduled." }))
      .mockResolvedValueOnce(Response.json({ ...active, reason: "detected_again" }))
      .mockResolvedValueOnce(Response.json({ error: "access expired" }, { status: 403 }));
    const openResource = vi.fn();
    await render(openResource);
    expect(fetch).toHaveBeenCalledWith(base + "/diagnose/runs/run-1/original-issue", expect.objectContaining({ signal: expect.any(AbortSignal) }));
    expect(host.querySelector("[role=status]")?.textContent).toBe("Detected");
    expect(host.querySelector("[aria-label='Original issue'] p")).toBeNull();
    await refresh();
    expect(host.querySelector("[role=status]")?.textContent).toBe("Cleared");
    expect(host.querySelector("h3")?.textContent).toBe("Original issue · Can't be scheduled");
    expect(host.textContent).toContain("All 2 pods are scheduled.");
    expect(host.querySelector("time")?.dateTime).toBe(active.checkedAt);
    expect(host.querySelector("time")?.textContent).toContain(new Date(active.checkedAt).toLocaleString());
    act(() => host.querySelector("button")?.click());
    expect(openResource).toHaveBeenCalledWith({ kind: "Deployment", group: "apps", namespace: "shop", name: "checkout" });
    await refresh();
    expect(host.textContent).toContain("The latest detection has a newer onset");
    await refresh();
    expect(host.querySelector("[aria-label='Original issue']")).toBeNull();
  });

  it("pauses while the window is hidden and treats incomplete evidence as unconfirmed", async () => {
    focusManager.setFocused(false);
    fetch.mockResolvedValue(Response.json({ ...active, status: "unknown", reason: "incomplete_read" }));
    await render();
    expect(fetch).not.toHaveBeenCalled();
    await act(async () => focusManager.setFocused(true));
    await act(async () => { await new Promise(resolve => setTimeout(resolve, 10)); });
    expect(host.querySelector("[role=status]")?.textContent).toBe("Unconfirmed");
  });

  it("puts recovery first and retires the earlier Apply, including an already open dialog", async () => {
    stubLayout();
    let observation = active;
    fetch.mockImplementation(async (url: string) => Response.json(
      url.endsWith("/original-issue") ? observation : {},
    ));
    const { findings, apply } = await mountFindings(true);
    await vi.waitFor(() => expect(apply()).toBeDefined());
    act(() => apply()!.click());
    expect(document.body.textContent).toContain("Apply fix");

    observation = { ...active, status: "cleared", reason: "healthy_target" };
    await refresh();
    const issue = findings.querySelector("[aria-label='Original issue']")!;
    const assessment = findings.querySelector(".investigation-assessment")!;
    expect(issue.compareDocumentPosition(assessment) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    expect(issue.querySelector("[role=status]")?.textContent).toBe("Cleared");
    expect(assessment.textContent).toContain("Earlier assessment");
    const earlier = [...findings.querySelectorAll("button")].find(
      (button) => button.textContent?.includes("Earlier recommendations"),
    )!;
    expect(earlier.getAttribute("aria-expanded")).toBe("false");
    expect(earlier.textContent).toContain("kept for reference");
    expect(document.body.textContent).not.toContain("Apply fix");
    act(() => earlier.click());
    expect(earlier.getAttribute("aria-expanded")).toBe("true");
    expect(apply()).toBeUndefined();

    observation = { ...active, status: "unknown", reason: "incomplete_read" };
    await refresh();
    expect(issue.querySelector("[role=status]")?.textContent).toBe("Unconfirmed");
    expect(apply()).toBeUndefined();

    observation = { ...active, status: "cleared", reason: "healthy_target" };
    await refresh();
    act(() => {
      stream.onEvent({ type: "turn", verify: true });
      stream.onEvent(diagnosisEvents.at(-1)!);
    });
    expect(apply()).toBeUndefined();
    expect(findings.querySelector(".investigation-assessment")?.textContent).toContain("AI recheck");
    expect(findings.textContent).toContain("Next steps from AI recheck");
    expect(findings.textContent).not.toContain("These steps are kept for reference");

    act(() => root.unmount());
    client.clear();
    root = createRoot(host);
    observation = { ...active, status: "unknown", reason: "unconfirmed_health" };
    await mountFindings(true);
    await vi.waitFor(() => expect(host.querySelector("[aria-label='Original issue'] [role=status]")?.textContent).toBe("Unconfirmed"));
    expect(host.textContent).toContain("Radar could not confirm the original issue is still active");
    expect(host.textContent).not.toContain("Apply…");
  });

  it("keeps Apply while the same workload issue stays detected across polls", async () => {
    stubLayout();
    // The shared evaluator reports pod churn under a still-failing workload as
    // the same detection; Findings must not retire the recommendation for it.
    let observation = active;
    fetch.mockImplementation(async (url: string) => Response.json(
      url.endsWith("/original-issue") ? observation : {},
    ));
    const { findings, apply } = await mountFindings(true);
    await vi.waitFor(() => expect(apply()).toBeDefined());
    await refresh();
    await refresh();
    expect(originalIssueRequests().length).toBeGreaterThanOrEqual(3);
    expect(findings.querySelector("[aria-label='Original issue'] [role=status]")?.textContent).toBe("Detected");
    expect(findings.textContent).not.toContain("Earlier recommendations");
    expect(apply()).toBeDefined();

    observation = { ...active, status: "unknown", reason: "recently_stable" };
    await refresh();
    expect(findings.textContent).toContain("Currently stable");
    expect(findings.textContent).not.toContain("Earlier recommendations");
    expect(apply()).toBeDefined();

    observation = { ...active, reason: "detected_again" };
    await refresh();
    expect(apply()).toBeDefined();

    act(() => {
      stream.onEvent({ type: "turn", verify: true });
      stream.onEvent({ type: "done", diagnosis: { healthy: true, rootCause: "", report: "Ready in the evidence checked.", remediation: [] } });
    });
    expect(findings.querySelector(".investigation-assessment")?.textContent).toContain(
      "Radar still detects the original issue on this resource.",
    );
  });

  it.each([
    ["a plain embed", undefined],
    ["a host without the original-issue read", false],
  ])("%s makes no original-issue request and leaves Apply to the assessment", async (_host, recovery) => {
    stubLayout();
    fetch.mockImplementation(async () => Response.json({}));
    const { findings, apply } = await mountFindings(recovery);
    await vi.waitFor(() => expect(apply()).toBeDefined());
    expect(originalIssueRequests()).toHaveLength(0);
    expect(findings.querySelector("[aria-label='Original issue']")).toBeNull();
    expect(findings.textContent).not.toContain("Radar could not confirm the original issue is still active");
  });
});
