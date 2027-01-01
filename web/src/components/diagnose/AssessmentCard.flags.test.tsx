// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { Diagnosis } from "../../api/diagnose";
import { AllClearCard } from "./AssessmentCard";
import type { InvestigationHealthSignal } from "./investigationState";

vi.mock("../ui/Tooltip", () => ({
  Tooltip: ({ children }: { children: React.ReactNode }) => children,
}));

const diagnosis = {
  healthy: true,
  summary: "Checkout is healthy.",
  certainty: "established",
  report: "It recovered.\n\n[[radar:evidence=0]]",
  rootCause: "",
  remediation: [],
  unresolved: [],
} as unknown as Diagnosis;

const finding = (
  groupId: string,
  title: string,
  sourceId = "diagnose",
): InvestigationHealthSignal => ({
  groupId,
  sourceId,
  title,
  status: "unaddressed",
});

describe("Radar findings a healthy answer leaves open", () => {
  let host: HTMLDivElement;
  let root: Root;
  const reveal = vi.fn();
  const writeText = vi.fn();

  const render = (healthSignals: InvestigationHealthSignal[]) =>
    act(() =>
      root.render(
        <AllClearCard
          diagnosis={diagnosis}
          animate={false}
          showDisclaimer={false}
          coverageLimited={false}
          evidenceConflict
          healthSignals={healthSignals}
          onRevealSource={reveal}
        />,
      ),
    );
  const notices = (status: string) =>
    [...host.querySelectorAll(`[data-health-flag="${status}"]`)] as HTMLElement[];
  const links = () =>
    [...host.querySelectorAll("button")].filter(
      (button) => button.textContent === "View the card",
    );
  const copied = async () => {
    const copy = host.querySelector<HTMLButtonElement>(
      "[data-assessment-headline] button",
    )!;
    await act(async () => copy.click());
    return writeText.mock.calls.at(-1)![0] as string;
  };

  beforeEach(() => {
    vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText },
      configurable: true,
    });
    writeText.mockReset().mockResolvedValue(undefined);
    reveal.mockReset();
    host = document.createElement("div");
    document.body.appendChild(host);
    root = createRoot(host);
  });
  afterEach(() => {
    act(() => root.unmount());
    host.remove();
    Reflect.deleteProperty(navigator, "clipboard");
    vi.unstubAllGlobals();
  });

  it("names a single finding in the notice itself", async () => {
    render([finding("g1", "CrashLoopBackOff")]);
    expect(notices("unaddressed").map((notice) => notice.textContent)).toEqual([
      "Radar also flagged CrashLoopBackOff · check that the answer covers itRadar couldn't tell whether the agent explained it. If not, this isn't an all-clear. View the card",
    ]);
    expect(host.querySelector("[data-health-flag] li")).toBeNull();
    links()[0].click();
    expect(reveal.mock.calls).toEqual([["diagnose", "g1"]]);
    expect(await copied()).toContain(
      "Radar flagged:\n- Radar also flagged CrashLoopBackOff · check that the answer covers it\n\nRead those cards",
    );
  });

  it("lists several findings in one notice, each with a link to its own card", async () => {
    render([
      finding("g1", "CrashLoopBackOff"),
      finding("g2", "api Error"),
      finding("g3", "api Error"),
      finding("g4", "Kubernetes events", "events"),
    ]);
    const [notice, ...others] = notices("unaddressed");
    expect(others).toEqual([]);
    expect(notice.textContent).toContain(
      "Radar also flagged 4 findings · check that the answer covers them",
    );
    expect(notice.textContent!.split("Radar couldn't tell")).toHaveLength(2);
    const titles = [
      "CrashLoopBackOff",
      "api Error (1 of 2)",
      "api Error (2 of 2)",
      "Kubernetes events",
    ];
    expect(
      [...notice.querySelectorAll("li")].map((row) => row.textContent),
    ).toEqual(titles.map((title) => `–${title} View the card`));
    expect(links().map((link) => link.getAttribute("aria-label"))).toEqual(
      titles.map((title) => `View the card for ${title}`),
    );
    for (const link of links()) link.click();
    expect(reveal.mock.calls).toEqual([
      ["diagnose", "g1"],
      ["diagnose", "g2"],
      ["diagnose", "g3"],
      ["events", "g4"],
    ]);
    expect(await copied()).toContain(
      [
        "Radar flagged:",
        "- Radar also flagged 4 findings · check that the answer covers them",
        ...titles.map((title) => `  - ${title}`),
        "",
        "Read those cards before treating this as an all-clear.",
      ].join("\n"),
    );
  });

  it("keeps each contradiction in its own notice above the answer", async () => {
    render([
      finding("g1", "Kubernetes events"),
      { ...finding("g2", "OOMKilled"), status: "contradiction", role: "cause" },
      finding("g3", "CrashLoopBackOff"),
      {
        ...finding("g4", "Readiness probe failing"),
        status: "contradiction",
        role: "symptom",
      },
    ]);
    expect(notices("contradiction")).toHaveLength(2);
    expect(notices("unaddressed")).toHaveLength(1);
    const text = host.textContent!;
    const order = [
      "The agent calls OOMKilled a cause and still reports healthy",
      "The agent calls Readiness probe failing a symptom and still reports healthy",
      "Checkout is healthy.",
      "Radar also flagged 2 findings",
    ].map((part) => text.indexOf(part));
    expect(order).not.toContain(-1);
    expect(order).toEqual([...order].sort((a, b) => a - b));
    for (const link of links()) link.click();
    expect(reveal.mock.calls.map(([, groupId]) => groupId)).toEqual([
      "g2",
      "g4",
      "g1",
      "g3",
    ]);
    expect(await copied()).toContain(
      [
        "- The agent calls OOMKilled a cause and still reports healthy",
        "- The agent calls Readiness probe failing a symptom and still reports healthy",
        "- Radar also flagged 2 findings · check that the answer covers them",
        "  - Kubernetes events",
        "  - CrashLoopBackOff",
      ].join("\n"),
    );
  });

  it("tells findings with one title apart across contradictions and the list", () => {
    render([
      finding("g1", "api Error"),
      { ...finding("g2", "api Error"), status: "contradiction", role: "cause" },
      { ...finding("g3", "api Error"), status: "contradiction", role: "cause" },
    ]);
    expect(links().map((link) => link.getAttribute("aria-label"))).toEqual([
      "View the card for api Error (2 of 3)",
      "View the card for api Error (3 of 3)",
      "View the card for api Error (1 of 3)",
    ]);
    for (const link of links()) link.click();
    expect(reveal.mock.calls.map(([, groupId]) => groupId)).toEqual([
      "g2",
      "g3",
      "g1",
    ]);
  });
});
