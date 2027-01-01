// @vitest-environment jsdom
import { act, useEffect } from "react";
import { createRoot, type Root } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";

import { observeConnectionStatus } from "../../api/connectionBinding";
import type { RunSummary } from "../../api/diagnose";
import {
  DiagnoseProvider,
  useDiagnose,
  useDiagnoseLayout,
} from "./DiagnoseContext";
import { DiagnoseSurface } from "./DiagnoseSurface";

const api = vi.hoisted(() => ({
  runs: [] as RunSummary[],
  consented: true,
  recordConsent: vi.fn(async () => {}),
  signinAnswered: () => {},
}));

// A sign-in check that answers only when the test says so.
vi.mock("../../hooks/useAgentSignin", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useAgentSignin: () => ({
    pending: true,
    rechecking: false,
    recheck: () => {},
    settle: () =>
      new Promise((resolve) => {
        api.signinAnswered = () => resolve(undefined);
      }),
  }),
}));

vi.mock("../../api/usage-data", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  recordUsageEvent: vi.fn(),
}));

vi.mock("../../api/diagnose", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  fetchAgents: async () => ({
    enabled: true,
    eligible: true,
    consented: { "claude:safeguarded": api.consented },
    agents: [
      {
        name: "claude",
        label: "Claude Code",
        path: "/bin/claude",
        version: "",
        present: true,
        supported: true,
        hosted: false,
        targetQuestions: true,
        profiles: ["safeguarded"],
        consentSurfaces: { safeguarded: "claude:safeguarded" },
      },
    ],
  }),
  recordConsent: api.recordConsent,
  listRuns: async () => ({ runs: api.runs }),
  getRun: vi.fn(() => new Promise(() => {})),
  subscribeRun: () => () => {},
}));

vi.mock("../../api/client", async (importOriginal) => ({
  ...(await importOriginal<object>()),
  useContexts: () => ({ data: [{ name: "cluster-a", isCurrent: true }] }),
}));

Object.assign(globalThis, {
  IS_REACT_ACT_ENVIRONMENT: true,
  ResizeObserver: class {
    observe() {}
    unobserve() {}
    disconnect() {}
  },
});
let root: Root;
// What a host does while the closed panel slides out.
let keepMounted = false;
const probe = {} as {
  d: ReturnType<typeof useDiagnose>;
  layout: ReturnType<typeof useDiagnoseLayout>;
};

function Probe() {
  const d = useDiagnose();
  const layout = useDiagnoseLayout();
  useEffect(() => {
    probe.d = d;
    probe.layout = layout;
  });
  return layout.open || keepMounted ? (
    <DiagnoseSurface isOpen={layout.open} />
  ) : null;
}

const flush = () =>
  act(async () => {
    await new Promise((resolve) => setTimeout(resolve, 0));
  });

const surface = () =>
  document.querySelector<HTMLElement>('[aria-label="AI investigations"]');
const button = (label: string) =>
  surface()!.querySelector<HTMLButtonElement>(`button[aria-label="${label}"]`)!;

function pressEscape(target: Element) {
  const event = new KeyboardEvent("keydown", {
    key: "Escape",
    bubbles: true,
    cancelable: true,
  });
  act(() => {
    target.dispatchEvent(event);
  });
  return event;
}

async function openPanel(open: () => void) {
  await act(async () =>
    root.render(
      <QueryClientProvider
        client={
          new QueryClient({ defaultOptions: { queries: { enabled: false } } })
        }
      >
        <DiagnoseProvider browserURLState={false}>
          <Probe />
        </DiagnoseProvider>
      </QueryClientProvider>,
    ),
  );
  await flush();
  await act(async () => open());
  await flush();
  expect(surface()).not.toBeNull();
}

beforeEach(() => {
  api.runs = [];
  api.consented = true;
  api.recordConsent.mockClear();
  keepMounted = false;
  localStorage.clear();
  const element = document.createElement("div");
  document.body.appendChild(element);
  root = createRoot(element);
});

afterEach(async () => {
  await act(async () => root.unmount());
  document.body.replaceChildren();
});

describe("Escape in the docked investigation panel", () => {
  it("moves focus into the docked panel on launch, closes on immediate Escape, and restores opener focus", async () => {
    api.runs = [
      {
        id: "run-cart",
        kind: "Deployment",
        group: "apps",
        namespace: "shop",
        name: "cart",
        context: "cluster-a",
        status: "running",
        createdAt: "2026-01-01T00:00:00Z",
        updatedAt: "2026-01-01T00:00:00Z",
      },
    ];
    const launcher = document.createElement("button");
    launcher.textContent = "Investigate";
    document.body.appendChild(launcher);
    launcher.focus();
    expect(document.activeElement).toBe(launcher);

    await openPanel(() => probe.d.openRun("run-cart"));
    expect(surface()!.contains(document.activeElement)).toBe(true);

    const event = pressEscape(document.activeElement!);
    expect(event.defaultPrevented).toBe(true);
    expect(probe.layout.open).toBe(false);
    expect(surface()).toBeNull();
    expect(document.activeElement).toBe(launcher);
  });

  it("closes the panel when focus is inside it", async () => {
    await openPanel(() => probe.d.openHome());
    const close = button("Close");
    close.focus();
    const event = pressEscape(close);
    expect(event.defaultPrevented).toBe(true);
    expect(probe.layout.open).toBe(false);
    expect(surface()).toBeNull();
  });

  it("closes the history overlay first, then the panel", async () => {
    api.runs = [
      {
        id: "run-cart",
        kind: "Deployment",
        group: "apps",
        namespace: "shop",
        name: "cart",
        context: "cluster-a",
        status: "running",
        createdAt: "2026-01-01T00:00:00Z",
        updatedAt: "2026-01-01T00:00:00Z",
      },
    ];
    await openPanel(() => probe.d.openRun("run-cart"));
    const history = button("Investigations");
    expect(history.getAttribute("aria-expanded")).toBe("false");
    await act(async () => history.click());
    expect(history.getAttribute("aria-expanded")).toBe("true");

    pressEscape(history);
    expect(history.getAttribute("aria-expanded")).toBe("false");
    expect(probe.layout.open).toBe(true);

    pressEscape(history);
    expect(probe.layout.open).toBe(false);
  });

  it("leaves the panel open when something inside it consumed the Escape", async () => {
    await openPanel(() => probe.d.openHome());
    const close = button("Close");
    close.addEventListener("keydown", (event) => event.preventDefault());
    pressEscape(close);
    expect(probe.layout.open).toBe(true);
  });

  it("does not close the maximized workspace surface", async () => {
    await openPanel(() => probe.d.openHome());
    await act(async () => probe.layout.setMaximized(true));
    pressEscape(button("Close"));
    expect(probe.layout.open).toBe(true);
  });
});

describe("the docked panel on its way out", () => {
  const launcherWithFocus = (label: string) => {
    const launcher = document.createElement("button");
    launcher.textContent = label;
    document.body.appendChild(launcher);
    launcher.focus();
    return launcher;
  };

  beforeEach(() => {
    keepMounted = true;
    api.runs = [
      {
        id: "run-cart",
        kind: "Deployment",
        group: "apps",
        namespace: "shop",
        name: "cart",
        context: "cluster-a",
        status: "running",
        createdAt: "2026-01-01T00:00:00Z",
        updatedAt: "2026-01-01T00:00:00Z",
      },
    ];
  });

  it("gives focus back at close and can no longer be used", async () => {
    const launcher = launcherWithFocus("Investigate");
    await openPanel(() => probe.d.openRun("run-cart"));
    pressEscape(document.activeElement!);
    expect(probe.layout.open).toBe(false);
    expect(surface()!.hasAttribute("inert")).toBe(true);
    expect(document.activeElement).toBe(launcher);
  });

  it("keeps showing the investigation it was closed on", async () => {
    await openPanel(() => probe.d.openRun("run-cart"));
    expect(surface()!.textContent).toContain("shop/cart");
    // Navigation dismissal also resets the view to Home.
    await act(async () => probe.d.dismissForNavigation());
    expect(probe.d.view).toBe("home");
    expect(surface()!.textContent).toContain("shop/cart");
  });

  it("returns focus to the latest opener when reopened before it has left", async () => {
    launcherWithFocus("First");
    await openPanel(() => probe.d.openRun("run-cart"));
    pressEscape(document.activeElement!);
    const second = launcherWithFocus("Second");
    await act(async () => probe.d.openRun("run-cart"));
    expect(surface()!.hasAttribute("inert")).toBe(false);
    expect(surface()!.contains(document.activeElement)).toBe(true);
    pressEscape(document.activeElement!);
    expect(document.activeElement).toBe(second);
  });

  it("starts the investigation over when reopened before it has left", async () => {
    const view = () => surface()!.querySelector("[data-investigation-findings-scroll]");
    await openPanel(() => probe.d.openRun("run-cart"));
    const first = view();
    expect(first).not.toBeNull();
    pressEscape(document.activeElement!);
    expect(view()).toBe(first);
    await act(async () => probe.d.openRun("run-cart"));
    expect(view()).not.toBeNull();
    expect(view()).not.toBe(first);
  });

  describe("an approval still waiting on the sign-in check", () => {
    const investigate = (name: string) =>
      probe.d.openInvestigation({
        kind: "Deployment",
        group: "apps",
        namespace: "shop",
        name,
      });
    const approve = () =>
      surface()!.querySelector<HTMLElement>("button.btn-brand")!;
    beforeEach(async () => {
      api.consented = false;
      observeConnectionStatus({ connectionId: "first" });
      await openPanel(() => investigate("cart"));
      expect(probe.d.needsConsent).toBe(true);
      await act(async () => approve().click());
      expect(approve().textContent).toContain("Checking sign-in");
    });

    it("is dropped when the panel closes", async () => {
      await act(async () => probe.d.close());
      await act(async () => investigate("payments"));
      await act(async () => api.signinAnswered());
      expect(api.recordConsent).not.toHaveBeenCalled();
    });

    it("is dropped when another resource replaces the one approved", async () => {
      await act(async () => investigate("payments"));
      expect(surface()!.textContent).toContain("shop/payments");
      expect(approve().textContent).not.toContain("Checking sign-in");
      await act(async () => api.signinAnswered());
      expect(api.recordConsent).not.toHaveBeenCalled();
    });

    it("is dropped when the cluster connection changes", async () => {
      await act(async () => observeConnectionStatus({ connectionId: "new" }));
      expect(probe.d.needsConsent).toBe(false);
      await act(async () => api.signinAnswered());
      expect(api.recordConsent).not.toHaveBeenCalled();
    });

    it("still counts when the same resource is asked about again", async () => {
      await act(async () => investigate("cart"));
      await act(async () => api.signinAnswered());
      expect(api.recordConsent).toHaveBeenCalledTimes(1);
    });
  });
});

describe("the docked panel's edge", () => {
  afterEach(() => {
    delete (document.body as { currentCSSZoom?: number }).currentCSSZoom;
    window.innerWidth = 1024;
  });

  it.each([1, 1.25, 1 / 1.5])("stays under the mouse at a page scale of %s", async (zoom) => {
    Object.defineProperty(document.body, "currentCSSZoom", { configurable: true, value: zoom });
    window.innerWidth = 2560;
    await openPanel(() => probe.d.openHome());
    const edge = surface()!.querySelector('[aria-label="Resize panel"]')!;
    const mouse = (type: string, clientX: number) =>
      act(() => {
        edge.dispatchEvent(new MouseEvent(type, { bubbles: true, clientX }));
      });
    const onScreen = 600 * zoom;
    mouse("mousedown", 2560 - 560 * zoom);
    expect(probe.layout.panelResizing).toBe(true);
    mouse("mousemove", 2560 - onScreen);
    mouse("mouseup", 2560 - onScreen);
    expect(probe.layout.panelResizing).toBe(false);
    expect(probe.layout.panelWidth).toBeCloseTo(600);
  });

  it("is let go when the panel closes during a drag", async () => {
    keepMounted = true;
    window.innerWidth = 2560;
    await openPanel(() => probe.d.openHome());
    const width = probe.layout.panelWidth;
    const mouse = (type: string, clientX: number) =>
      act(() => {
        (type === "mousedown"
          ? surface()!.querySelector('[role="separator"]')!
          : document
        ).dispatchEvent(new MouseEvent(type, { bubbles: true, clientX }));
      });
    mouse("mousedown", 1000);
    await act(async () => probe.d.close());
    expect(probe.layout.panelResizing).toBe(false);
    mouse("mousemove", 900);
    expect(probe.layout.panelWidth).toBe(width);
  });
});
