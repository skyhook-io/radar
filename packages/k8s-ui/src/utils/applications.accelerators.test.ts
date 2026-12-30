import { describe, expect, it } from "vitest";
import {
  formatAppAcceleratorLabel,
  summarizeAppAccelerators,
  type AppWorkload,
} from "./applications";

function wl(partial: Partial<AppWorkload>): AppWorkload {
  return {
    kind: "Deployment",
    namespace: "ml",
    name: "w",
    health: "healthy",
    ready: 1,
    desired: 1,
    restarts: 0,
    ...partial,
  };
}

describe("summarizeAppAccelerators", () => {
  it("returns empty array for CPU-only workloads", () => {
    expect(summarizeAppAccelerators([wl({ name: "api" }), wl({ name: "web" })])).toEqual([]);
  });

  it("sums matching keys and keeps distinct GPU, MIG, and neuron unit keys separate", () => {
    const out = summarizeAppAccelerators([
      wl({
        name: "vllm-a",
        accelerators: [{ resourceKey: "nvidia.com/gpu", requested: 2, templatePerPod: 2 }],
      }),
      wl({
        name: "vllm-b",
        accelerators: [
          { resourceKey: "nvidia.com/gpu", requested: 4, templatePerPod: 2 },
          { resourceKey: "nvidia.com/mig-1g.5gb", requested: 2, templatePerPod: 1 },
        ],
      }),
      wl({
        name: "infer-neuron-core",
        accelerators: [{ resourceKey: "aws.amazon.com/neuroncore", requested: 4, templatePerPod: 2 }],
      }),
      wl({
        name: "infer-neuron-dev",
        accelerators: [{ resourceKey: "aws.amazon.com/neurondevice", requested: 1, templatePerPod: 1 }],
      }),
    ]);

    expect(out).toEqual([
      { resourceKey: "nvidia.com/gpu", requested: 6, lowerBound: false, isGpu: true },
      { resourceKey: "nvidia.com/mig-1g.5gb", requested: 2, lowerBound: false, isGpu: true },
      { resourceKey: "aws.amazon.com/neuroncore", requested: 4, lowerBound: false, isGpu: false },
      { resourceKey: "aws.amazon.com/neurondevice", requested: 1, lowerBound: false, isGpu: false },
    ]);
    expect(formatAppAcceleratorLabel(out[0])).toBe("6 nvidia.com/gpu requested");
    expect(formatAppAcceleratorLabel(out[1])).toBe("2 MIG 1g.5gb requested");
    expect(formatAppAcceleratorLabel(out[2])).toBe("4 NeuronCores requested");
    expect(formatAppAcceleratorLabel(out[3])).toBe("1 Neuron device requested");
    expect(formatAppAcceleratorLabel({ resourceKey: "aws.amazon.com/neuron", requested: 2 })).toBe("2 Neuron devices requested");
  });

  it("marks lowerBound when any workload lacks Pod visibility", () => {
    const out = summarizeAppAccelerators([
      wl({ name: "a", accelerators: [{ resourceKey: "nvidia.com/gpu", requested: 2, templatePerPod: 2 }] }),
      wl({ name: "b", accelerators: [{ resourceKey: "nvidia.com/gpu", templatePerPod: 4 }] }),
    ]);
    expect(out[0]).toMatchObject({ resourceKey: "nvidia.com/gpu", requested: 2, lowerBound: true });
    expect(formatAppAcceleratorLabel(out[0])).toBe("≥2 nvidia.com/gpu requested");

    const zeroLower = summarizeAppAccelerators([
      wl({ name: "scaled-zero", accelerators: [{ resourceKey: "nvidia.com/gpu", requested: 0, templatePerPod: 2 }] }),
      wl({ name: "unobserved", accelerators: [{ resourceKey: "nvidia.com/gpu", templatePerPod: 4 }] }),
    ]);
    expect(zeroLower[0]).toMatchObject({ resourceKey: "nvidia.com/gpu", requested: 0, lowerBound: true });
    expect(formatAppAcceleratorLabel(zeroLower[0])).toBe("≥0 nvidia.com/gpu requested");
  });

  it("distinguishes verified zero requested from unobserved pods and labels template source", () => {
    expect(
      formatAppAcceleratorLabel({ resourceKey: "nvidia.com/gpu", requested: 0, templatePerPod: 1 }),
    ).toBe("0 requested · 1 × nvidia.com/gpu/pod");
    expect(
      formatAppAcceleratorLabel({ resourceKey: "nvidia.com/gpu", templatePerPod: 2 }),
    ).toBe("2 × nvidia.com/gpu/pod (template)");
    expect(
      formatAppAcceleratorLabel({ resourceKey: "nvidia.com/gpu" }),
    ).toBe("nvidia.com/gpu declared");
  });
});
