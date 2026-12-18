// @vitest-environment jsdom
import { act, type ReactNode } from "react";
import { createRoot, type Root } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { MemoryRouter } from "react-router-dom";
import { afterEach, beforeEach, expect, it, vi } from "vitest";

import { DiagnoseError, type SubscribeHandlers } from "../../api/diagnose";
import { EXAMPLE_INVESTIGATION_RUN } from "./exampleInvestigation";
import { InvestigationView } from "./InvestigationView";

let stream: SubscribeHandlers;
const addTurn = vi.fn();
const refreshRuns = vi.fn();
vi.mock("../../api/diagnose", async (importOriginal) => ({
  ...(await importOriginal<typeof import("../../api/diagnose")>()),
  subscribeRun: (_id: string, handlers: SubscribeHandlers) => {
    stream = handlers;
    queueMicrotask(() => handlers.onEvent({ type: "replay_complete" } as never));
    return () => {};
  },
  addTurn: (...args: unknown[]) => addTurn(...args),
}));
vi.mock("./DiagnoseContext", () => ({
  useDiagnose: () => ({
    refreshRuns,
    openInvestigation: vi.fn(),
    openQuestion: vi.fn(),
    startError: null,
    startRefusal: null,
    dismissError: vi.fn(),
    agents: [],
  }),
}));
vi.mock("../../context/ThemeContext", () => ({
  useTheme: () => ({ theme: "light", setTheme: vi.fn(), toggleTheme: vi.fn() }),
}));
vi.mock("../ui/Tooltip", () => ({
  Tooltip: ({ children }: { children: ReactNode }) => children,
}));

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });
let root: Root;
let container: HTMLDivElement;

beforeEach(() => {
  vi.stubGlobal("fetch", vi.fn());
  vi.stubGlobal(
    "ResizeObserver",
    class {
      observe() {}
      unobserve() {}
      disconnect() {}
    },
  );
  vi.stubGlobal("matchMedia", (query: string) => ({
    matches: false,
    media: query,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
  }));
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  container.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  addTurn.mockReset();
  refreshRuns.mockReset();
});

function typeInto(textarea: HTMLTextAreaElement, value: string) {
  const setter = Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, "value")!.set!;
  setter.call(textarea, value);
  textarea.dispatchEvent(new Event("input", { bubbles: true }));
}

async function mountFollowupBox() {
  await act(async () => {
    root.render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <InvestigationView run={{ ...EXAMPLE_INVESTIGATION_RUN, id: "run-1", canContinue: true }} agentLabel="Claude Code" maximized />
        </MemoryRouter>
      </QueryClientProvider>,
    );
  });
  const box = await vi.waitFor(() => {
    const el = container.querySelector<HTMLTextAreaElement>('textarea[placeholder="Ask a follow-up or refine…"]');
    expect(el).not.toBeNull();
    return el!;
  });
  return box;
}

async function send(box: HTMLTextAreaElement, question: string) {
  await act(async () => typeInto(box, question));
  await act(async () => {
    container.querySelector<HTMLButtonElement>('button[aria-label="Send follow-up"]')!.click();
  });
}

it("gives a refused follow-up back with the reason, instead of losing it", async () => {
  const question = "é".repeat(2001);
  addTurn.mockRejectedValue(new DiagnoseError(400, "question is too long (at most 2000 characters)"));
  const box = await mountFollowupBox();
  await send(box, question);

  expect(addTurn).toHaveBeenCalledWith("run-1", { question });
  await vi.waitFor(() => expect(container.textContent).toContain("question is too long (at most 2000 characters)"));
  expect(box.value).toBe(question);
});

it("does not give back a follow-up when the network failed, since the server may have taken it", async () => {
  addTurn.mockRejectedValue(new TypeError("Failed to fetch"));
  const box = await mountFollowupBox();
  await send(box, "why did it restart?");

  await vi.waitFor(() =>
    expect(container.textContent).toContain("Couldn't send."),
  );
  expect(box.value).toBe("");
});

async function mountStream(run: typeof EXAMPLE_INVESTIGATION_RUN) {
  await act(async () => {
    root.render(
      <QueryClientProvider client={new QueryClient()}>
        <MemoryRouter>
          <InvestigationView run={run} agentLabel="Radar" maximized />
        </MemoryRouter>
      </QueryClientProvider>,
    );
  });
}

it("closes a replay that the server marked failed without an error frame, but respects a newer turn", async () => {
  await mountStream({
    ...EXAMPLE_INVESTIGATION_RUN,
    id: "interrupted",
    status: "error",
    updatedAt: "2026-12-01T10:30:00Z",
  });
  await act(async () => {
    stream.onReplayStart?.();
    stream.onEvent({ type: "turn", recordedAt: "2026-12-01T10:00:00Z" });
    stream.onEvent({
      type: "replay_complete",
      recordedAt: "2026-12-01T10:31:00Z",
    });
  });
  expect(container.textContent).toContain(
    "The investigation ended without a saved result.",
  );
  expect(container.textContent).not.toContain("elapsed");
  await act(async () => {
    stream.onReplayStart?.();
    stream.onEvent({
      type: "turn",
      recordedAt: "2026-12-01T10:32:00Z",
      question: "Check again",
    });
    stream.onEvent({
      type: "replay_complete",
      recordedAt: "2026-12-01T10:32:05Z",
    });
  });
  expect(container.textContent).toContain("5s elapsed");
});

it.each(["stopped", "error"] as const)(
  "uses the latest %s summary for a partial first turn on reconnect",
  async (status) => {
    const run = {
      ...EXAMPLE_INVESTIGATION_RUN,
      agent: status === "stopped" ? "hub" : "local",
      id: "cut-short",
      updatedAt: "2026-12-01T10:30:00Z",
    };
    await mountStream({ ...run, status: "running" });
    await act(async () => {
      stream.onReplayStart?.();
      stream.onEvent({
        type: "turn",
        recordedAt: status === "stopped" ? run.updatedAt : undefined,
      });
      stream.onEvent({ type: "replay_complete" });
    });
    await mountStream({ ...run, status });
    await act(async () => {
      stream.onReplayStart?.();
      stream.onEvent({ type: "replay_complete" });
    });
    expect(container.textContent).toContain(
      status === "stopped" ? "Investigation stopped." : "ended without a saved result",
    );
    expect(container.textContent).not.toContain("elapsed");
    expect(refreshRuns).toHaveBeenCalledTimes(1);
  },
);

it("uses the hosted turn claim for a replayed follow-up without event timestamps", async () => {
  vi.useFakeTimers();
  vi.setSystemTime(new Date("2026-12-01T10:30:09Z"));
  const run = {
    ...EXAMPLE_INVESTIGATION_RUN,
    id: "hosted",
    agent: "hub",
    createdAt: "2026-12-01T10:00:00Z",
    updatedAt: "2026-12-01T10:00:05Z",
  };
  await mountStream({ ...run, status: "done" });
  await mountStream({
    ...run,
    status: "running",
    updatedAt: "2026-12-01T10:30:00Z",
  });
  await act(async () => {
    stream.onReplayStart?.();
    stream.onEvent({ type: "turn" });
    stream.onEvent({ type: "done" });
    stream.onEvent({ type: "turn", question: "Check again" });
    stream.onEvent({ type: "thinking", token: "Looking for events." });
    stream.onEvent({ type: "replay_complete" });
  });
  expect(container.textContent).toContain("9s elapsed");
  expect(container.textContent).not.toContain("Reasoning…");
  expect(container.textContent).toContain("Waiting for an update…");
  await act(async () => {
    vi.advanceTimersByTime(20_000);
    stream.onReplayStart?.();
    stream.onEvent({ type: "replay_complete" });
    vi.advanceTimersByTime(11_000);
  });
  expect(container.textContent?.match(/No update for 31s/g)).toHaveLength(2);
  expect(container.textContent).toContain("40s elapsed");
});

it("keeps the turn and silence clocks through refresh and reconnect, then resets only on new activity", async () => {
  vi.useFakeTimers();
  const at = (seconds: number) =>
    new Date(1_800_000_000_000 + seconds * 1000).toISOString();
  vi.setSystemTime(new Date(at(223))); // browser is 40s ahead of the server
  const run = {
    ...EXAMPLE_INVESTIGATION_RUN,
    id: "run-1",
    createdAt: at(0),
    status: "running" as const,
  };
  await mountStream(run);
  const search = { id: "first", tool: "search", status: "done" as const };
  await act(async () => {
    stream.onReplayStart?.();
    stream.onEvent({ type: "turn", recordedAt: at(0) });
    stream.onEvent({ type: "step", recordedAt: at(9), step: search });
    stream.onEvent({
      type: "thinking",
      recordedAt: at(10),
      token: "Checking results.",
    });
    stream.onEvent({ type: "replay_complete", recordedAt: at(183) });
  });
  expect(container.textContent).toContain("3m 3s elapsed");
  expect(container.textContent?.match(/No update for 2m 53s/g)).toHaveLength(2);
  expect(container.textContent).toContain("Last call was Search");
  await act(async () => {
    stream.onReplayStart?.();
    stream.onEvent({ type: "replay_complete", recordedAt: at(183) });
    vi.advanceTimersByTime(1000);
  });
  expect(container.textContent).toContain("No update for 2m 54s");
  await act(async () => {
    stream.onEvent({
      type: "step",
      recordedAt: at(184),
      step: { ...search, id: "second" },
    });
  });
  expect(container.textContent).not.toContain("No update");
  expect(container.textContent).toContain("3m 4s elapsed");
  await act(async () => {
    stream.onEvent({ type: "done" });
    stream.onEvent({
      type: "turn",
      recordedAt: at(184),
      question: "What changed?",
    });
    vi.advanceTimersByTime(4000);
  });
  expect(container.textContent).toContain("4s elapsed");
  expect(container.textContent).not.toContain("3m");
  await act(async () => {
    stream.onEvent({
      type: "error",
      error: "Radar restarted during this investigation.",
    });
  });
  expect(container.textContent).toContain(
    "Radar restarted during this investigation.",
  );
  expect(container.textContent).not.toContain("elapsed");
});
