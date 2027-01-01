// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { getApiBase, setApiBase } from "../../api/config";
import { observeConnectionStatus } from "../../api/connectionBinding";
import { DiagnoseError } from "../../api/diagnose";
import {
  DiagnoseProvider,
  useDiagnose,
  useDiagnoseLayout,
} from "./DiagnoseContext";
import { runTargetKey } from "./target";

const api = vi.hoisted(() => ({
  createRun: vi.fn(),
  fullQuestions: true,
  targetedQuestions: false,
  recordConsent: vi.fn(),
  consented: {} as Record<string, boolean>,
  runs: [] as unknown[],
}));

vi.mock("../../api/diagnose", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  fetchAgents: async () => ({
    enabled: true,
    eligible: true,
    consented: api.consented,
    agents: [
      {
        name: "claude",
        label: "Claude Code",
        path: "/bin/claude",
        version: "",
        present: true,
        supported: true,
        profiles: ["safeguarded"],
        consentSurfaces: { safeguarded: "claude:safeguarded" },
        questions: api.fullQuestions,
        targetQuestions: api.targetedQuestions,
      },
    ],
  }),
  listRuns: async () => ({ runs: api.runs }),
  getRun: vi.fn(),
  createRun: api.createRun,
  recordConsent: api.recordConsent,
}));

const cluster = vi.hoisted(() => ({ name: "cluster-a" as string | undefined }));
vi.mock("../../api/client", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useContexts: () => ({
    data: cluster.name ? [{ name: cluster.name, isCurrent: true }] : undefined,
  }),
}));

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });
let root: Root;
let diagnose: ReturnType<typeof useDiagnose>;
let layout: ReturnType<typeof useDiagnoseLayout>;

function capture(seenDiagnose: typeof diagnose, seenLayout: typeof layout) {
  diagnose = seenDiagnose;
  layout = seenLayout;
}

function Probe() {
  capture(useDiagnose(), useDiagnoseLayout());
  return null;
}

const flush = () =>
  act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0));
  });

const question = {
  kind: "",
  group: "",
  namespace: "",
  name: "",
  question: "checkout returns 502s",
  namespaces: ["shop"],
  lookBack: "1h",
  fromComposer: true,
};

beforeEach(async () => {
  api.createRun.mockReset();
  api.fullQuestions = true;
  api.targetedQuestions = false;
  api.recordConsent.mockReset();
  api.consented = {};
  api.runs = [];
  cluster.name = "cluster-a";
  localStorage.clear();
  const element = document.createElement("div");
  document.body.appendChild(element);
  root = createRoot(element);
  await act(async () =>
    root.render(
      <DiagnoseProvider browserURLState={false}>
        <Probe />
      </DiagnoseProvider>,
    ),
  );
  await flush();
});

afterEach(async () => {
  await act(async () => root.unmount());
  document.body.replaceChildren();
});

describe("starting from a question", () => {
  it("never starts a run whose consent was cancelled while being recorded", async () => {
    let recorded!: () => void;
    api.recordConsent.mockReturnValue(
      new Promise<void>((resolve) => (recorded = resolve)),
    );
    await act(async () => diagnose.openInvestigation(question));
    expect(diagnose.needsConsent).toBe(true);
    await act(async () => diagnose.approveConsent());
    await act(async () => diagnose.cancelConsent());
    await act(async () => recorded());
    await flush();
    expect(api.createRun).not.toHaveBeenCalled();
    expect(diagnose.questionDraft?.text).toBe("checkout returns 502s");
  });

  it("gives a refused start's question back to the composer", async () => {
    api.consented = { "claude:safeguarded": true };
    await act(async () => diagnose.recheckAgents());
    api.createRun.mockRejectedValue(
      new DiagnoseError(409, "too many investigations running"),
    );
    await act(async () => diagnose.openInvestigation(question));
    await flush();
    expect(diagnose.startError).toContain("too many");
    expect(diagnose.questionDraft).toMatchObject({
      text: "checkout returns 502s",
      namespaces: ["shop"],
      restore: true,
    });
  });

  it("leaves a saved draft alone when a run is started from elsewhere", async () => {
    api.consented = { "claude:safeguarded": true };
    await act(async () => diagnose.recheckAgents());
    await act(async () => diagnose.saveQuestionDraft({ text: "draft B" }));
    api.createRun.mockRejectedValue(new DiagnoseError(409, "refused"));
    await act(async () =>
      diagnose.openInvestigation({ ...question, fromComposer: undefined }),
    );
    await flush();
    expect(diagnose.questionDraft?.text).toBe("draft B");
  });

  it("hands back an explicit all-namespaces choice as it was", async () => {
    api.consented = { "claude:safeguarded": true };
    await act(async () => diagnose.recheckAgents());
    api.createRun.mockRejectedValue(new DiagnoseError(409, "refused"));
    await act(async () =>
      diagnose.openInvestigation({ ...question, namespaces: [] }),
    );
    await flush();
    expect(diagnose.questionDraft?.namespaces).toEqual([]);
  });

  it("points a resource's running indicator at the live run, a question run included", async () => {
    const run = (id: string, question?: string) => ({
      id,
      kind: "Deployment",
      group: "apps",
      namespace: "shop",
      name: "api",
      context: "cluster-a",
      status: "running",
      question,
      createdAt: "2026-10-28T09:00:00Z",
      updatedAt: "2026-10-28T09:00:00Z",
    });
    const key = runTargetKey("Deployment", "shop", "api", "apps");
    api.runs = [run("asked", "why?")];
    await act(async () => diagnose.refreshRuns());
    await flush();
    expect(layout.runningRunIds.get(key)).toBe("asked");
    api.runs = [run("asked", "why?"), run("plain")];
    await act(async () => diagnose.refreshRuns());
    await flush();
    expect(layout.runningRunIds.get(key)).toBe("plain");
  });

  it("drops a start waiting on consent when the cluster changes", async () => {
    let recorded!: () => void;
    api.recordConsent.mockReturnValue(
      new Promise<void>((resolve) => (recorded = resolve)),
    );
    await act(async () =>
      diagnose.openInvestigation({
        ...question,
        kind: "Deployment",
        group: "apps",
        namespace: "shop",
        name: "api",
      }),
    );
    expect(diagnose.needsConsent).toBe(true);
    await act(async () => diagnose.approveConsent());
    cluster.name = "cluster-b";
    await act(async () =>
      root.render(
        <DiagnoseProvider browserURLState={false}>
          <Probe />
        </DiagnoseProvider>,
      ),
    );
    await act(async () => recorded());
    await flush();
    expect(diagnose.needsConsent).toBe(false);
    expect(api.createRun).not.toHaveBeenCalled();
    expect(diagnose.questionDraft).toMatchObject({
      text: "checkout returns 502s",
      context: "cluster-a",
    });
  });

  it("takes the consent card down when the connection changes under it", async () => {
    await act(async () => diagnose.openInvestigation(question));
    await act(async () => observeConnectionStatus({ connectionId: "first" }));
    expect(diagnose.needsConsent).toBe(true);
    await act(async () => observeConnectionStatus({ connectionId: "second" }));
    expect(diagnose.needsConsent).toBe(false);
    expect(diagnose.questionDraft?.text).toBe("checkout returns 502s");
  });

  it("doesn't start through another cluster's address", async () => {
    let recorded!: () => void;
    api.recordConsent.mockReturnValue(
      new Promise<void>((resolve) => (recorded = resolve)),
    );
    const base = getApiBase();
    try {
      await act(async () => diagnose.openInvestigation(question));
      await act(async () => diagnose.approveConsent());
      setApiBase("/c/b/api");
      await act(async () => recorded());
      await flush();
      expect(api.createRun).not.toHaveBeenCalled();
      expect(diagnose.needsConsent).toBe(false);
    } finally {
      setApiBase(base);
    }
  });

  it("records no consent when approved after the address changed", async () => {
    const base = getApiBase();
    try {
      await act(async () => diagnose.openInvestigation(question));
      setApiBase("/c/b/api");
      await act(async () => diagnose.approveConsent());
      await flush();
      expect(api.recordConsent).not.toHaveBeenCalled();
      expect(diagnose.needsConsent).toBe(false);
    } finally {
      setApiBase(base);
    }
  });

  it("drops a start when a new connection and its context arrive together", async () => {
    const rerender = () =>
      act(async () => {
        root.render(
          <DiagnoseProvider browserURLState={false}>
            <Probe />
          </DiagnoseProvider>,
        );
      });
    cluster.name = undefined;
    observeConnectionStatus({ connectionId: "a-2" });
    await rerender();
    await act(async () => diagnose.openInvestigation(question));
    cluster.name = "cluster-b";
    await act(async () => {
      observeConnectionStatus({ connectionId: "b-2" });
      root.render(
        <DiagnoseProvider browserURLState={false}>
          <Probe />
        </DiagnoseProvider>,
      );
    });
    expect(diagnose.needsConsent).toBe(false);
  });

  it("doesn't start on a new connection before the contexts list catches up", async () => {
    let recorded!: () => void;
    api.recordConsent.mockReturnValue(
      new Promise<void>((resolve) => (recorded = resolve)),
    );
    observeConnectionStatus({ connectionId: "a-1" });
    await act(async () => diagnose.openInvestigation(question));
    await act(async () => diagnose.approveConsent());
    observeConnectionStatus({ connectionId: "b-1" });
    await act(async () => recorded());
    await flush();
    expect(api.createRun).not.toHaveBeenCalled();
    expect(diagnose.needsConsent).toBe(false);
  });

  it("protects a start opened before the cluster was known", async () => {
    const rerender = () =>
      act(async () =>
        root.render(
          <DiagnoseProvider browserURLState={false}>
            <Probe />
          </DiagnoseProvider>,
        ),
      );
    cluster.name = undefined;
    await rerender();
    await act(async () => diagnose.openInvestigation(question));
    expect(diagnose.needsConsent).toBe(true);
    cluster.name = "cluster-a";
    await rerender();
    cluster.name = "cluster-b";
    await rerender();
    await flush();
    expect(diagnose.needsConsent).toBe(false);
    expect(diagnose.questionDraft?.context).toBe("cluster-a");
  });
});

it("requires one selected resource on target-only agents, including starts replayed after consent", async () => {
  api.fullQuestions = false;
  api.targetedQuestions = true;
  api.recordConsent.mockResolvedValue(undefined);
  await act(async () => diagnose.recheckAgents());
  await act(async () => diagnose.openInvestigation(question));
  await act(async () => diagnose.approveConsent());
  await flush();
  expect(api.createRun).not.toHaveBeenCalled();
  expect(diagnose.startError).toContain("Choose a resource");
  expect(diagnose.questionDraft?.text).toBe(question.question);
});

it("sends the exact pinned resource and question, without the composer's local state", async () => {
  api.fullQuestions = false;
  api.targetedQuestions = true;
  api.consented = { "claude:safeguarded": true };
  await act(async () => diagnose.recheckAgents());
  expect(diagnose.questions).toBe(false);
  expect(diagnose.targetQuestions).toBe(true);
  api.createRun.mockResolvedValue({ id: "run-resource" });
  await act(async () => diagnose.openInvestigation({ ...question, kind: "Deployment", group: "apps", namespace: "shop", name: "checkout" }));
  expect(api.createRun.mock.calls[0][0]).toEqual({
    kind: "Deployment", group: "apps", namespace: "shop", name: "checkout",
    question: question.question, namespaces: question.namespaces, lookBack: "1h",
  });
});

describe("the panel's place", () => {
  afterEach(() => {
    delete (document.body as { currentCSSZoom?: number }).currentCSSZoom;
    window.innerWidth = 1024;
  });

  it("follows the width the page really has when Radar Desktop scales it", async () => {
    const zoomTo = (zoom: number) =>
      act(() => {
        Object.defineProperty(document.body, "currentCSSZoom", {
          configurable: true,
          value: zoom,
        });
        window.dispatchEvent(new CustomEvent("radar:desktop-zoom"));
      });
    window.innerWidth = 1280;
    zoomTo(1);
    expect(layout.panelNarrow).toBe(true);
    zoomTo(1 / 1.5);
    expect(layout.panelNarrow).toBe(false);
    zoomTo(1.5);
    expect(layout.panelNarrow).toBe(true);

    zoomTo(1 / 1.5);
    await act(async () => root.unmount());
    root = createRoot(document.body.appendChild(document.createElement("div")));
    await act(async () =>
      root.render(
        <DiagnoseProvider browserURLState={false}>
          <Probe />
        </DiagnoseProvider>,
      ),
    );
    expect(layout.panelNarrow).toBe(false);
  });
});
