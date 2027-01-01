import { expect, it } from "vitest";
import fixtures from "../../../../../../pkg/kubevirt/testdata/status.json";
import { groupsOf, project, tool } from "../evidenceFixtures";
import { conditionStatusTone } from "../cardParts";

function card(name: string) {
  const { status } = fixtures.vms.find((c) => c.name === name)!.object;
  const conditions = status.conditions;
  const captured = groupsOf(project([tool("vm", "get_resource", {
    resource: { apiVersion: "kubevirt.io/v1", kind: "VirtualMachine", metadata: { name: "db", namespace: "vms" }, status },
    resourceContext: { statusSummary: { conditions } },
  })]).groups, "resource")[0].latest;
  if (captured.data.type !== "resource") throw new Error("Expected resource evidence");
  const ready = conditions!.find((c) => c.type === "Ready")!;
  expect(ready.status).toBe("False");
  return { tone: captured.tone, ready: conditionStatusTone(ready, captured.data.resource) };
}

it("does not call a stopped VM a problem for its Ready=False", () => {
  expect(card("halted")).toEqual({ tone: "neutral", ready: "neutral" });
});

it.each([["missing PVC", "unhealthy"], ["guest rejected by the hypervisor", "degraded"]])(
  "keeps %s adverse", (name, ready) => {
    expect(card(name)).toEqual({ tone: "warning", ready });
  });
