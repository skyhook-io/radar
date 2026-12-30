// @vitest-environment jsdom
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, describe, expect, it, vi } from "vitest";
import type { AgentInfo } from "../../api/diagnose";
import { AISettingsSection, type AIDraft } from "./AISettings";

Object.assign(globalThis, { IS_REACT_ACT_ENVIRONMENT: true });

const agent: AgentInfo = {
  name: "claude",
  label: "Claude Code",
  path: "/bin/claude",
  version: "",
  present: true,
  supported: true,
  profiles: ["safeguarded"],
  consentSurfaces: { safeguarded: "claude:safeguarded" },
};

const draft = (turnTimeoutMinutes: string): AIDraft => ({
  agent: "claude",
  profile: "safeguarded",
  model: "",
  effort: "",
  turnTimeoutMinutes,
});

let root: Root;
let container: HTMLDivElement;

beforeEach(() => {
  container = document.createElement("div");
  document.body.appendChild(container);
  root = createRoot(container);
});

afterEach(() => {
  act(() => root.unmount());
  document.body.replaceChildren();
});

function render(value: string, onChange = vi.fn()) {
  act(() => {
    root.render(
      <AISettingsSection
        available
        agents={[agent]}
        hosted={false}
        agentLabel="Claude Code"
        draft={draft(value)}
        defaultTurnTimeoutSeconds={900}
        onChange={onChange}
        onHistoryCleared={() => {}}
      />,
    );
  });
  return onChange;
}

describe("AI settings turn timeout", () => {
  it("edits whole minutes and shows the server default", () => {
    const onChange = render("");
    expect(container.textContent).toContain("server default (15m)");
    const input = container.querySelector(
      "#ai-turn-timeout-minutes",
    ) as HTMLInputElement;
    act(() => {
      Object.getOwnPropertyDescriptor(
        HTMLInputElement.prototype,
        "value",
      )!.set!.call(input, "60");
      input.dispatchEvent(new Event("input", { bubbles: true }));
    });
    expect(onChange).toHaveBeenCalledWith({ turnTimeoutMinutes: "60" });
  });

  it("explains an out-of-range value before it is saved", () => {
    render("0");
    expect(container.textContent).toContain("Use 1 to 1440 minutes");
    expect(
      container
        .querySelector("#ai-turn-timeout-minutes")
        ?.getAttribute("aria-invalid"),
    ).toBe("true");
  });

  it("does not offer a control to a server that cannot apply it", () => {
    act(() => {
      root.render(
        <AISettingsSection
          available
          agents={[agent]}
          hosted={false}
          agentLabel="Claude Code"
          draft={draft("")}
          defaultTurnTimeoutSeconds={null}
          onChange={() => {}}
          onHistoryCleared={() => {}}
        />,
      );
    });
    expect(container.querySelector("#ai-turn-timeout-minutes")).toBeNull();
  });
});
