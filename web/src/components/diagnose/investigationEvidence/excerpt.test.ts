import { describe, expect, it } from "vitest";
import { storyExcerpt } from "./excerpt";
import type { InvestigationEvidenceObservation } from "./types";

function observation(
  data: InvestigationEvidenceObservation["data"],
): InvestigationEvidenceObservation {
  return {
    source: { id: "s1", turnIndex: 0 },
    revision: 1,
    title: "t",
    data,
  } as unknown as InvestigationEvidenceObservation;
}

describe("storyExcerpt", () => {
  it("keeps a log card's newest two selected lines even when compact, the rest behind the fold", () => {
    const logs = observation({
      type: "logs",
      pod: "api-1",
      container: "api",
      previous: false,
      warnings: [],
      logs: { lines: ["a", "b", "c", "d"], totalLines: 4, matchedLines: 4 },
    } as never);
    expect(storyExcerpt(logs, [], { compact: true })).toEqual({
      kind: "lines",
      head: ["c", "d"],
      rest: ["a", "b"],
    });

    const tailOnly = observation({
      type: "logs",
      pod: "api-1",
      container: "api",
      previous: false,
      warnings: [],
      logs: {
        lines: [],
        tail: ["INFO starting", "Killed"],
        totalLines: 2,
        matchedLines: 0,
      },
    } as never);
    expect(storyExcerpt(tailOnly, [], { compact: true })).toEqual({
      kind: "lines",
      head: ["INFO starting", "Killed"],
      rest: [],
    });

    const matchedWithTail = observation({
      type: "logs",
      pod: "api-1",
      container: "api",
      previous: false,
      warnings: [],
      logs: {
        lines: ["WARN deprecated env var"],
        tail: ["INFO booting", "Killed"],
        totalLines: 3,
        matchedLines: 1,
      },
    } as never);
    expect(storyExcerpt(matchedWithTail, [], { compact: false })).toEqual({
      kind: "lines",
      head: ["WARN deprecated env var"],
      rest: [],
      tail: ["INFO booting", "Killed"],
    });

    // Split panic tails (>12 lines with goroutine 1 at the head and an omission
    // marker in the middle) must stay intact rather than slicing off the head.
    const splitPanicTail = [
      "goroutine 1 [running]:",
      ...Array.from({ length: 9 }, (_, i) => `frame ${i}`),
      "... (40 lines omitted) ...",
      ...Array.from({ length: 10 }, (_, i) => `worker ${i}`),
    ];
    const panicWithSplitTail = observation({
      type: "logs",
      pod: "api-1",
      container: "api",
      previous: true,
      warnings: [],
      logs: {
        lines: ["panic: nil pointer"],
        tail: splitPanicTail,
        totalLines: 62,
        matchedLines: 1,
      },
    } as never);
    const panicExcerpt = storyExcerpt(panicWithSplitTail, [], {
      compact: false,
    });
    expect(panicExcerpt).toMatchObject({ kind: "lines" });
    if (panicExcerpt?.kind === "lines") {
      expect(panicExcerpt.tail?.[0]).toBe("goroutine 1 [running]:");
      expect(panicExcerpt.tail?.[panicExcerpt.tail.length - 1]).toBe(
        "worker 9",
      );
    }

    // Tail-only split panic card preserves goroutine 1 behind the fold instead
    // of slicing off the head to 12 lines.
    const tailOnlyPanic = observation({
      type: "logs",
      pod: "api-1",
      container: "api",
      previous: true,
      warnings: [],
      logs: {
        lines: [],
        tail: splitPanicTail,
        totalLines: 62,
        matchedLines: 1,
      },
    } as never);
    const tailOnlyExcerpt = storyExcerpt(tailOnlyPanic, [], { compact: false });
    expect(tailOnlyExcerpt).toMatchObject({
      kind: "lines",
      head: ["worker 8", "worker 9"],
    });
    if (tailOnlyExcerpt?.kind === "lines") {
      expect(tailOnlyExcerpt.rest[0]).toBe("goroutine 1 [running]:");
    }

    // Omission sentinels do not consume the 2 real lines of inline preview,
    // and the intervening marker stays visible so non-adjacent lines never look contiguous.
    const gapped = observation({
      type: "logs",
      pod: "api-1",
      container: "api",
      previous: true,
      warnings: [],
      logs: {
        lines: ["FATAL root cause", "... (18 lines omitted) ...", "ERROR exit"],
        totalLines: 20,
        matchedLines: 20,
      },
    } as never);
    expect(storyExcerpt(gapped, [], { compact: true })).toEqual({
      kind: "lines",
      head: ["FATAL root cause", "... (18 lines omitted) ...", "ERROR exit"],
      rest: [],
    });

    // Terminal omission marker on a tail-only card stays visible in head.
    const terminalOmitted = observation({
      type: "logs",
      pod: "api-1",
      container: "api",
      previous: true,
      warnings: [],
      logs: {
        lines: [],
        tail: ["INFO last short line", "... (1 lines omitted) ..."],
        totalLines: 3,
        matchedLines: 0,
      },
    } as never);
    expect(storyExcerpt(terminalOmitted, [], { compact: true })).toEqual({
      kind: "lines",
      head: ["INFO last short line", "... (1 lines omitted) ..."],
      rest: [],
    });
  });

  it("shows a placed chart whatever its role, folding a compact one the story does not rest on", () => {
    const metrics = observation({ type: "metrics", origin: "query" } as never);
    expect(
      storyExcerpt(metrics, [{ role: "context" }], { compact: false }),
    ).toEqual({ kind: "chart", size: "short", folded: false });
    expect(
      storyExcerpt(metrics, [{ role: "rules_out" }], { compact: true }),
    ).toEqual({ kind: "chart", size: "short", folded: true });
    // The agent marks a card compact for the prose's flow, so a symptom
    // placed compact still starts open.
    expect(
      storyExcerpt(metrics, [{ role: "symptom" }], { compact: true }),
    ).toEqual({ kind: "chart", size: "full", folded: false });
    expect(
      storyExcerpt(metrics, [{ role: "context" }, { role: "cause" }], {
        compact: true,
      }),
    ).toEqual({ kind: "chart", size: "full", folded: false });
    expect(
      storyExcerpt(metrics, [{ role: "cause" }], {
        compact: true,
        preview: true,
      }),
    ).toBeUndefined();
  });

  it("picks the workload's own rows from a ranking and the findings on it from a posture card", () => {
    const ranking = observation({
      type: "ranking",
      kind: "pods",
      sort: "memory",
      scope: "namespace shop",
      rows: [
        { kind: "Pod", name: "other", cpu: "1m", memory: "1Mi", target: false },
        { kind: "Pod", name: "api-1", cpu: "2m", memory: "2Mi", target: true },
      ],
    } as never);
    expect(storyExcerpt(ranking, [], { compact: false })).toMatchObject({
      kind: "ranking",
      rows: [{ name: "api-1" }],
    });
    expect(
      storyExcerpt(ranking, [{ subject: { kind: "Pod", name: "other" } }], {
        compact: false,
      }),
    ).toMatchObject({
      kind: "ranking",
      rows: [{ name: "other" }, { name: "api-1" }],
    });
    const posture = observation({
      type: "posture",
      source: "audit",
      scope: "namespace shop",
      findings: [
        {
          kind: "Deployment",
          name: "api",
          check: "runAsRoot",
          severity: "high",
          message: "m",
          target: true,
        },
      ],
    } as never);
    expect(storyExcerpt(posture, [], { compact: false })).toMatchObject({
      kind: "posture",
      findings: [{ check: "runAsRoot" }],
    });
  });

  it("shows the rows a citation names on a listing, and nothing for an unnamed one", () => {
    const listing = observation({
      type: "inventory",
      scope: "namespace shop",
      resources: [{ kind: "ConfigMap", namespace: "shop", name: "cfg" }],
    } as never);
    expect(storyExcerpt(listing, [], { compact: false })).toBeUndefined();
    expect(
      storyExcerpt(
        listing,
        [{ subject: { kind: "ConfigMap", namespace: "shop", name: "cfg" } }],
        { compact: false },
      ),
    ).toMatchObject({ kind: "rows", entries: [{ matches: 1 }] });
  });

  it("extracts clickable Chaos Mesh experiments for chaos observations", () => {
    const chaos = observation({
      type: "chaos",
      chaos: {
        experiments: [
          {
            ref: {
              group: "chaos-mesh.org",
              kind: "NetworkChaos",
              namespace: "chaos-ops",
              name: "net-loss",
            },
            state: "injecting",
            action: "loss (50%)",
            mode: "all",
            namespaces: ["shop"],
            selector: "labels=app=api",
            injected_pods: 2,
          },
          {
            ref: {
              group: "chaos-mesh.org",
              kind: "Schedule",
              namespace: "chaos-ops",
              name: "nightly-kill",
            },
            state: "scheduled",
            chaos_kind: "PodChaos",
            action: "pod-kill",
            schedule: "@every 10m",
          },
        ],
        omitted: 1,
      },
    } as never);
    expect(storyExcerpt(chaos, [], { compact: false })).toMatchObject({
      kind: "chaos",
      experiments: [{ ref: { name: "net-loss" } }, { ref: { name: "nightly-kill" } }],
      omitted: 1,
    });
    expect(
      storyExcerpt(
        chaos,
        [{ subject: { kind: "NetworkChaos", namespace: "chaos-ops", name: "net-loss" } }],
        { compact: false },
      ),
    ).toMatchObject({
      kind: "chaos",
      experiments: [{ ref: { name: "net-loss" } }],
    });
    expect(storyExcerpt(chaos, [], { compact: true })).toBeUndefined();

    // Slicing more than 3 experiments includes locally dropped items in omitted.
    const many = observation({
      type: "chaos",
      chaos: {
        experiments: [1, 2, 3, 4].map((n) => ({
          ref: {
            group: "chaos-mesh.org",
            kind: "NetworkChaos",
            namespace: "chaos-ops",
            name: `exp-${n}`,
          },
          state: "injecting",
          action: "delay (50ms)",
        })),
        omitted: 2,
      },
    } as never);
    expect(storyExcerpt(many, [], { compact: false })).toMatchObject({
      kind: "chaos",
      experiments: [
        { ref: { name: "exp-1" } },
        { ref: { name: "exp-2" } },
        { ref: { name: "exp-3" } },
      ],
      omitted: 3,
    });
  });
});
