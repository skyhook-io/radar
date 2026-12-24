import { describe, expect, it } from "vitest";
import { describeToolCall, investigationRunningLabel } from "./toolCallLabel";

describe("describeToolCall", () => {
  it("never invents a singular from a kind", () => {
    expect(
      describeToolCall(
        "get_resource",
        JSON.stringify({ kind: "Ingress", namespace: "web", name: "edge" }),
      ),
    ).toBe("Reading Ingress web/edge");
    expect(
      describeToolCall("list_resources", JSON.stringify({ kind: "ingresses" })),
    ).toBe("Listing Ingresses");
  });

  it("scopes the runtime inventory to its namespace", () => {
    expect(
      describeToolCall(
        "get_runtime_versions",
        JSON.stringify({ runtime: "php" }),
      ),
    ).toBe("Reading runtime versions of running images");
    expect(
      describeToolCall(
        "get_runtime_versions",
        JSON.stringify({ namespace: "shop", runtime: "php" }),
      ),
    ).toBe("Reading runtime versions of running images in shop");
  });

  it("names the target from the call's arguments", () => {
    expect(
      describeToolCall(
        "get_resource",
        JSON.stringify({ kind: "deployment", namespace: "shop", name: "api" }),
      ),
    ).toBe("Reading Deployment shop/api");
    expect(
      describeToolCall(
        "get_pod_logs",
        JSON.stringify({
          namespace: "shop",
          name: "api-7d4",
          container: "api",
          previous: true,
        }),
      ),
    ).toBe("Reading logs for pod shop/api-7d4 / api (previous instance)");
    expect(
      describeToolCall(
        "list_resources",
        JSON.stringify({ kind: "configmaps", namespace: "shop" }),
      ),
    ).toBe("Listing Configmaps in shop");
    expect(
      describeToolCall(
        "list_resources",
        JSON.stringify({
          kind: "pods",
          namespace: "shop",
          label_selector: "app=api",
        }),
      ),
    ).toBe("Listing Pods in shop matching app=api");
    expect(
      describeToolCall("search", JSON.stringify({ query: "metrics-server" })),
    ).toBe("Searching for “metrics-server”");
  });
  it("falls back to the tool name when arguments are missing or malformed", () => {
    expect(describeToolCall("get_changes", "not json")).toBe(
      "Reading recent changes",
    );
    expect(describeToolCall("some_new_tool", undefined)).toBe("Some New Tool");
  });
});

describe("investigationRunningLabel", () => {
  const read = {
    tool: "get_resource",
    status: "done",
    summary: JSON.stringify({
      kind: "deployment",
      namespace: "shop",
      name: "api",
    }),
  };
  it("names the call in flight, keeps a finished one briefly, then waits", () => {
    expect(
      investigationRunningLabel({
        lastTool: { ...read, status: "running" },
        calls: 1,
        quietFor: 20000,
        elapsedSeconds: 9,
      }),
    ).toEqual({
      current: "Reading Deployment shop/api…",
      meta: "1 call · 9s",
    });
    expect(
      investigationRunningLabel({
        lastTool: read,
        calls: 3,
        quietFor: 7999,
        elapsedSeconds: 30,
      }).current,
    ).toBe("Reading Deployment shop/api…");
    expect(
      investigationRunningLabel({
        lastTool: read,
        calls: 3,
        quietFor: 8000,
        elapsedSeconds: 30,
      }),
    ).toEqual({ current: "Waiting for an update…", meta: "3 calls · 30s" });
  });
  it("shows fresh reasoning after a call without claiming it continues through silence", () => {
    const progress = { calls: 1, lastTool: read, reasoning: true, elapsedSeconds: 42 };
    expect(investigationRunningLabel({ ...progress, quietFor: 1 }).current).toBe(
      "Reasoning…",
    );
    expect(
      investigationRunningLabel({ ...progress, quietFor: 8000 }).current,
    ).toBe("Waiting for an update…");
    expect(
      investigationRunningLabel({ ...progress, quietFor: 30_000 }).current,
    ).toBe("No update for 30s · Last call was Get Resource");
  });
  it("distinguishes a pending call from a finished one after a long silence", () => {
    const progress = { calls: 1, quietFor: 30_000, elapsedSeconds: 35 };
    expect(
      investigationRunningLabel({
        ...progress,
        lastTool: { ...read, status: "running" },
      }).current,
    ).toBe("No update for 30s · Waiting for Get Resource");
    expect(
      investigationRunningLabel({ ...progress, lastTool: read }).current,
    ).toBe("No update for 30s · Last call was Get Resource");
    expect(investigationRunningLabel({ ...progress, calls: 0 }).current).toBe(
      "No update for 30s",
    );
  });
  it("says Investigating with nothing read yet and omits a timer under two seconds", () => {
    expect(
      investigationRunningLabel({ calls: 0, quietFor: 0, elapsedSeconds: 1 }),
    ).toEqual({ current: "Investigating…", meta: "" });
  });
});
