import { describe, expect, it } from "vitest";
import { renderToString } from "react-dom/server";
import { PrimaryNavRail } from "./PrimaryNavRail";

function renderRail(
  whatsNew?: { unread: boolean; onOpen: () => void },
  showGPUs?: boolean,
) {
  return renderToString(
    <PrimaryNavRail
      activeView="home"
      onNavigate={() => {}}
      pinned
      onTogglePinned={() => {}}
      showGPUs={showGPUs}
      whatsNew={whatsNew}
    />,
  );
}

describe("PrimaryNavRail", () => {
  it("always surfaces Capacity — the view reads cluster capacity across every node manager, not just Karpenter", () => {
    expect(renderRail()).toContain("Capacity");
  });

  it("hides GPUs on CPU-only clusters and places GPUs right between Capacity and Cost when discovered", () => {
    const cpuOnly = renderRail();
    expect(cpuOnly).not.toContain("GPUs");

    const withGPUs = renderRail(undefined, true);
    expect(withGPUs).toContain("GPUs");
    const checksIdx = withGPUs.indexOf("Checks");
    const capacityIdx = withGPUs.indexOf("Capacity");
    const gpusIdx = withGPUs.indexOf("GPUs");
    const costIdx = withGPUs.indexOf("Cost");
    expect(checksIdx).toBeGreaterThan(-1);
    expect(capacityIdx).toBeGreaterThan(checksIdx);
    expect(gpusIdx).toBeGreaterThan(capacityIdx);
    expect(costIdx).toBeGreaterThan(gpusIdx);
  });

  it("shows What's new only when the host has notes, and marks it while unread", () => {
    expect(renderRail()).not.toContain("What&#x27;s new");
    const read = renderRail({ unread: false, onOpen: () => {} });
    expect(read).toContain("What&#x27;s new");
    expect(read).not.toContain("(unread)");
    expect(renderRail({ unread: true, onOpen: () => {} })).toContain("(unread)");
  });

  it("links the community as an external link in both rail modes", () => {
    const render = (pinned: boolean) =>
      renderToString(
        <PrimaryNavRail
          activeView="home"
          onNavigate={() => {}}
          pinned={pinned}
          onTogglePinned={() => {}}
          communityUrl="https://radarhq.io/slack"
        />,
      );
    expect(renderRail()).not.toContain("radarhq.io/slack");
    const pinned = render(true);
    expect(pinned).toMatch(/<a[^>]*href="https:\/\/radarhq.io\/slack"[^>]*target="_blank"/);
    expect(render(false)).toContain('href="https://radarhq.io/slack"');
  });
});
