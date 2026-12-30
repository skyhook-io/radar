// @vitest-environment jsdom
import { act, useEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { DiagnoseProvider, useDiagnose } from "./DiagnoseContext";

const api = vi.hoisted(() => ({ createRun: vi.fn() }));

vi.mock("../../api/diagnose", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  fetchAgents: async () => ({
    enabled: true,
    eligible: true,
    turnTimeoutSeconds: 900,
    consented: { "claude:safeguarded": true },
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
      },
    ],
  }),
  listRuns: async () => ({ runs: [] }),
  getRun: vi.fn(() => new Promise(() => {})),
  createRun: api.createRun,
}));

vi.mock("../../api/client", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useContexts: () => ({ data: [{ name: "cluster-a", isCurrent: true }] }),
}));

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });
let root: Root;
const probe = {} as { d: ReturnType<typeof useDiagnose> };

function Probe() {
  const d = useDiagnose();
  useEffect(() => {
    probe.d = d;
  });
  return null;
}

const flush = () =>
  act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0));
  });

beforeEach(async () => {
  api.createRun.mockReset();
  localStorage.clear();
  sessionStorage.clear();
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
  sessionStorage.clear();
});

it("keeps the timeout in tab session storage and sends it with new runs", async () => {
  expect(probe.d.defaultTurnTimeoutSeconds).toBe(900);
  expect(probe.d.turnTimeoutSeconds).toBeNull();
  await act(async () => probe.d.setTurnTimeoutSeconds(3600));
  expect(sessionStorage.getItem("radar-ai-turn-timeout-seconds")).toBe("3600");

  api.createRun.mockResolvedValue({ id: "run-timeout" });
  await act(async () =>
    probe.d.openInvestigation({
      kind: "Pod",
      group: "",
      namespace: "shop",
      name: "cart-0",
    }),
  );
  await flush();
  expect(api.createRun.mock.calls[0]?.[1]).toMatchObject({
    turnTimeoutSeconds: 3600,
  });

  await act(async () => probe.d.setTurnTimeoutSeconds(null));
  expect(sessionStorage.getItem("radar-ai-turn-timeout-seconds")).toBeNull();
});
