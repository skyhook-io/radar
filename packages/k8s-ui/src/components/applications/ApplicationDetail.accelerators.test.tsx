// @vitest-environment jsdom
import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";
import { act } from "react";
import { createRoot } from "react-dom/client";
import { ApplicationDetail } from "./ApplicationDetail";
import type { AppRow } from "../../utils/applications";

function gpuMultiWorkloadApp(): AppRow {
  return {
    key: "app:ml/chat-stack",
    name: "chat-stack",
    namespace: "ml",
    tier: 2,
    confidence: "high",
    health: "healthy",
    workloads: [
      {
        kind: "Deployment",
        namespace: "ml",
        name: "chat-api",
        workload_class: "service",
        health: "healthy",
        ready: 2,
        desired: 2,
        restarts: 0,
      },
      {
        kind: "Deployment",
        namespace: "ml",
        name: "vllm-worker",
        workload_class: "service",
        health: "healthy",
        ready: 2,
        desired: 2,
        restarts: 0,
        accelerators: [{ resourceKey: "nvidia.com/gpu", requested: 4, templatePerPod: 2 }],
      },
      {
        kind: "JobSet",
        group: "jobset.x-k8s.io",
        namespace: "ml",
        name: "eval-batch",
        workload_class: "job",
        health: "healthy",
        ready: 0,
        desired: 0,
        restarts: 0,
        accelerators: [{ resourceKey: "nvidia.com/mig-1g.5gb", requested: 2 }],
      },
    ],
  };
}

describe("ApplicationDetail multi-workload accelerator requests", () => {
  it("renders per-key GPU summary in Context Strip and row chips in WorkloadsMatrix without merging keys", () => {
    const html = renderToStaticMarkup(
      <ApplicationDetail
        app={gpuMultiWorkloadApp()}
        onBack={() => {}}
        renderWorkload={() => <div />}
      />,
    );
    expect(html).toContain("GPUs");
    expect(html).toContain("4 nvidia.com/gpu requested");
    expect(html).toContain("2 MIG 1g.5gb requested");
  });

  it("renders zero GPU markup for CPU-only multi-workload apps", () => {
    const cpuApp: AppRow = {
      ...gpuMultiWorkloadApp(),
      workloads: gpuMultiWorkloadApp().workloads.map(({ accelerators: _omit, ...w }) => w),
    };
    const html = renderToStaticMarkup(
      <ApplicationDetail app={cpuApp} onBack={() => {}} renderWorkload={() => <div />} />,
    );
    expect(html).not.toContain("nvidia.com/gpu");
    expect(html).not.toContain("Accelerators");
    expect(html).not.toContain("requested");
  });

  it("navigates to metrics tab on workload accelerator chip click", () => {
    (globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;
    const onSelectWorkload = vi.fn();
    const host = document.createElement("div");
    document.body.appendChild(host);
    const root = createRoot(host);

    act(() => {
      root.render(
        <ApplicationDetail
          app={gpuMultiWorkloadApp()}
          onBack={() => {}}
          selectedWorkloadKey={null}
          onSelectWorkload={onSelectWorkload}
          renderWorkload={() => <div />}
        />,
      );
    });

    const buttons = [...host.querySelectorAll("button")];
    const vllmChip = buttons.find((b) => b.textContent?.includes("4 nvidia.com/gpu requested"));
    const jobSetChip = buttons.find((b) => b.textContent?.includes("2 MIG 1g.5gb requested"));
    expect(vllmChip).toBeDefined();
    expect(jobSetChip).toBeDefined();

    act(() => {
      vllmChip!.click();
    });
    expect(onSelectWorkload).toHaveBeenCalledWith("Deployment/ml/vllm-worker", { tab: "metrics" });

    act(() => {
      jobSetChip!.click();
    });
    expect(onSelectWorkload).toHaveBeenCalledWith("JobSet.jobset.x-k8s.io/ml/eval-batch", undefined);

    act(() => root.unmount());
    host.remove();
  });
});
