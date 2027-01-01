import { describe, expect, it, vi } from "vitest";
import { renderToStaticMarkup } from "react-dom/server";

import {
  AnalysisStory,
  resolveStoryPlacements,
  type StoryPlacementLoss,
  type StoryPlacementTarget,
} from "./AnalysisStory";
import type { InvestigationCaseItem } from "./investigationCase";

function target(index: number, observationId: string): StoryPlacementTarget {
  return {
    item: {
      index,
      role: "cause",
      claim: "",
      placement: "card",
      groupId: `group-${observationId}`,
      source: { id: `src-${observationId}` },
      observation: {
        source: { id: `src-${observationId}` },
        revision: 1,
        title: `Card ${observationId}`,
      },
    } as unknown as InvestigationCaseItem,
    domId: `story-group-${observationId}`,
  };
}

const resolver =
  (table: Record<number, StoryPlacementTarget | StoryPlacementLoss>) =>
  (index: number) =>
    table[index] ?? ("invalid" as const);

describe("resolveStoryPlacements", () => {
  it("places the first block marker per observation and references the rest", () => {
    const story = resolveStoryPlacements(
      "A.\n\n[[radar:evidence=0]]\n\nAgain [[radar:evidence=0]] and [[radar:evidence=1]].\n\n[[radar:evidence=1]]\n\n[[radar:evidence=0]]",
      resolver({ 0: target(0, "a"), 1: target(1, "a") }),
    );
    // Item 1 resolves to the same observation as item 0: one card, not two.
    expect(story.byIndex.get(0)?.kind).toBe("placed");
    expect(story.byIndex.get(1)?.kind).toBe("reference");
    expect(story.placedCount).toBe(1);
  });

  it("renders one card for a repeated block marker and keeps the paragraph when nothing places", () => {
    const repeated = resolveStoryPlacements(
      "[[radar:evidence=0]]\n\nAgain:\n\n[[radar:evidence=0]]",
      resolver({ 0: target(0, "a") }),
    );
    expect(repeated.placedAt.get(0)).toBe(0);
    const html = renderToStaticMarkup(
      <AnalysisStory
        placements={resolveStoryPlacements(
          "Opening paragraph.\n\n[[radar:evidence=2]]\n\nMore.",
          resolver({ 2: "unlinked" }),
        )}
        renderPlacement={() => null}
        onReveal={vi.fn()}
      />,
    );
    expect(html).toContain("Opening paragraph.");
    expect(html).toContain('data-story-lost-support="unlinked"');
  });

  it("names which kind of loss each unrendered citation is", () => {
    const html = renderToStaticMarkup(
      <AnalysisStory
        placements={resolveStoryPlacements(
          "One [[radar:evidence=0]]. Two [[radar:evidence=1]]. Three [[radar:evidence=2]].",
          resolver({ 0: "invalid", 1: "unlinked", 2: "unplaced" }),
        )}
        renderPlacement={() => null}
        onReveal={vi.fn()}
      />,
    );
    expect(html).toMatch(
      /data-story-lost-support="invalid"[^>]*>.*?unknown citation/,
    );
    expect(html).toMatch(
      /data-story-lost-support="unlinked"[^>]*>.*?unverified/,
    );
    expect(html).toMatch(
      /data-story-lost-support="unplaced"[^>]*>.*?unclear citation/,
    );
  });

  it("places a card under the paragraph that first mentions it inline, and drops that marker from the sentence", () => {
    const story = resolveStoryPlacements(
      "Envoy boots [[radar:evidence=0]] then hangs on xDS.\n\nLater, see [[radar:evidence=0]] again.",
      resolver({ 0: target(0, "a") }),
    );
    expect(story.segments.map((segment) => segment.kind)).toEqual([
      "prose",
      "placement",
      "prose",
    ]);
    expect(story.segments[1]).toEqual({
      kind: "placement",
      index: 0,
      auto: true,
    });
    expect(story.placedAt.get(0)).toBe(1);
    expect((story.segments[0] as { markdown: string }).markdown).toBe(
      "Envoy boots then hangs on xDS.",
    );
    expect((story.segments[2] as { markdown: string }).markdown).toContain(
      "#radar-evidence-0",
    );
    const html = renderToStaticMarkup(
      <AnalysisStory
        placements={resolveStoryPlacements(
          "Envoy boots [[radar:evidence=0]] then hangs on xDS.\n\nLater, see [[radar:evidence=0]] again.",
          resolver({ 0: target(0, "a") }),
        )}
        renderPlacement={() => <div data-card>card</div>}
        onReveal={vi.fn()}
        openRequest={1}
      />,
    );
    expect(html).toContain("data-card");
    expect(html).toContain("↑");
  });

  it("keeps an inline mention a reference when the agent places that card on its own line later, pointing down", () => {
    const html = renderToStaticMarkup(
      <AnalysisStory
        placements={resolveStoryPlacements(
          "First [[radar:evidence=0]] here.\n\nThen:\n\n[[radar:evidence=0]]",
          resolver({ 0: target(0, "a") }),
        )}
        renderPlacement={() => <div data-card>card</div>}
        onReveal={vi.fn()}
        openRequest={1}
      />,
    );
    expect(html).toContain("↓");
    expect(html.match(/data-card/g)).toHaveLength(1);
  });

  it("places two cards that share one source and revision when they are different groups", () => {
    const shared = (index: number, group: string): StoryPlacementTarget => ({
      item: {
        index,
        role: "context",
        claim: "",
        placement: "card",
        groupId: group,
        source: { id: "src-bundle" },
        observation: {
          source: { id: "src-bundle" },
          revision: 1,
          title: group,
        },
      } as unknown as InvestigationCaseItem,
      domId: `story-${group}`,
    });
    const story = resolveStoryPlacements(
      "[[radar:evidence=0]]\n\n[[radar:evidence=1]]",
      resolver({ 0: shared(0, "logs"), 1: shared(1, "events") }),
    );
    expect(story.placedCount).toBe(2);
    expect(story.byIndex.get(1)?.kind).toBe("placed");
  });

  it("keeps the compact flag of an inline marker it auto-places, and tidies only the marker's hole", () => {
    const story = resolveStoryPlacements(
      "Line one  \nline two says [[radar:evidence=0|compact]], then more.",
      resolver({ 0: target(0, "a") }),
    );
    expect(story.segments).toEqual([
      {
        kind: "prose",
        markdown: "Line one  \nline two says, then more.",
      },
      { kind: "placement", index: 0, auto: true, compact: true },
    ]);
    const breaks = (report: string) =>
      (
        resolveStoryPlacements(report, resolver({ 0: target(0, "a") }))
          .segments[0] as { markdown: string }
      ).markdown;
    expect(breaks("Says [[radar:evidence=0]]  \nnext")).toBe("Says  \nnext");
    expect(breaks("Says  \n[[radar:evidence=0]] next")).toBe("Says  \nnext");
  });

  it("keeps the agent's own-line placement when a twin item on the same card was mentioned inline first", () => {
    const story = resolveStoryPlacements(
      "Inline [[radar:evidence=1]] first.\n\nLater:\n\n[[radar:evidence=0]]",
      resolver({ 0: target(0, "a"), 1: target(1, "a") }),
    );
    expect(story.segments.map((segment) => segment.kind)).toEqual([
      "prose",
      "prose",
      "placement",
    ]);
    expect(story.byIndex.get(1)?.kind).toBe("reference");
    expect(story.placedAt.get(1)).toBe(2);
    expect(story.placedCount).toBe(1);
  });

  it("points a chip past the placement cap down, to Captured results", () => {
    const table: Record<number, StoryPlacementTarget | StoryPlacementLoss> = {};
    for (let i = 0; i < 8; i += 1) table[i] = target(i, `o${i}`);
    const markers = Array.from(
      { length: 6 },
      (_, i) => `[[radar:evidence=${i}]]`,
    ).join("\n\n");
    const html = renderToStaticMarkup(
      <AnalysisStory
        placements={resolveStoryPlacements(
          `${markers}\n\nSee [[radar:evidence=7]] here.`,
          resolver(table),
        )}
        renderPlacement={() => <div data-card>card</div>}
        onReveal={vi.fn()}
        openRequest={1}
      />,
    );
    expect(html.match(/data-card/g)).toHaveLength(6);
    expect(html).toContain('data-story-ref-direction="down"');

    const ownLine = renderToStaticMarkup(
      <AnalysisStory
        placements={resolveStoryPlacements(
          Array.from({ length: 7 }, (_, i) => `[[radar:evidence=${i}]]`).join(
            "\n\n",
          ),
          resolver(table),
        )}
        renderPlacement={() => <div data-card>card</div>}
        onReveal={vi.fn()}
        openRequest={1}
      />,
    );
    expect(ownLine.match(/data-card/g)).toHaveLength(6);
    expect(ownLine).toContain('data-story-ref-direction="down"');
    expect(ownLine).not.toContain('data-story-ref-direction="up"');
  });

  it("caps placed cards and says why each lost item is lost", () => {
    const markers = Array.from(
      { length: 8 },
      (_, i) => `[[radar:evidence=${i}]]`,
    ).join("\n\n");
    const table: Record<number, StoryPlacementTarget | StoryPlacementLoss> = {};
    for (let i = 0; i < 8; i += 1) table[i] = target(i, `o${i}`);
    const story = resolveStoryPlacements(markers, resolver(table));
    expect(story.placedCount).toBe(6);
    expect(story.byIndex.get(7)?.kind).toBe("reference");

    const lost = resolveStoryPlacements(
      "[[radar:evidence=3]]\n\nx [[radar:evidence=3]] [[radar:evidence=4]]",
      resolver({ 3: "unlinked", 4: "unplaced" }),
    );
    expect(lost.byIndex.get(3)).toEqual({ kind: "lost", reason: "unlinked" });
    expect(lost.byIndex.get(4)).toEqual({ kind: "lost", reason: "unplaced" });
  });
});

describe("AnalysisStory", () => {
  const render = (report: string, open = false) =>
    renderToStaticMarkup(
      <AnalysisStory
        placements={resolveStoryPlacements(
          report,
          resolver({
            0: target(0, "crash"),
            1: target(1, "chart"),
            2: "unlinked",
          }),
        )}
        renderPlacement={(t, { compact }) => (
          <div data-placed={t.domId} data-compact={compact ? "1" : "0"}>
            {t.item.observation?.title}
          </div>
        )}
        onReveal={vi.fn()}
        openRequest={open ? 1 : 0}
      />,
    );

  it("previews from the first paragraph through an early card, compact, and nothing after", () => {
    const html = render(
      "Intro paragraph.\n\nThe container dies on start.\n\n[[radar:evidence=0]]\n\nThen a second thought.\n\n[[radar:evidence=1]]",
    );
    expect(html).toContain("The container dies on start.");
    expect(html).toContain('data-placed="story-group-crash"');
    expect(html).toContain('data-compact="1"');
    expect(html).toContain("Intro paragraph.");
    // The paragraph behind the fold shows only as the faded, aria-hidden teaser.
    expect(html).toContain("data-story-teaser");
    expect(html.split("Then a second thought.").length).toBe(2);
    expect(html).not.toContain("story-group-chart");
    expect(html).toContain("Expand");
    expect(html).toContain('data-story-open="false"');
  });

  it("previews only the opening paragraph when the first card comes late", () => {
    const html = render(
      "## What happened\n\nOpening.\n\nSecond.\n\nThird.\n\n[[radar:evidence=0]]\n\nLast.",
    );
    expect(html).toContain("What happened");
    expect(html).toContain("Opening.");
    expect(html).toContain("Second.");
    expect(html).toContain("data-story-teaser");
    expect(html).not.toContain("Third.");
    expect(html).not.toContain("story-group-crash");
    expect(html).toContain("Expand");
  });

  it("does not count headings toward an early card", () => {
    const html = render(
      "## What happened\n\nOpening.\n\n## Why\n\nSecond.\n\n[[radar:evidence=0]]\n\nLast.",
    );
    expect(html).toContain("Second.");
    expect(html).toContain("story-group-crash");
  });

  it("opens to the whole story with full cards, reference chips and visible lost support", () => {
    const html = render(
      "Intro.\n\n[[radar:evidence=0]]\n\nSee [[radar:evidence=0]] and [[radar:evidence=2]].",
      true,
    );
    expect(html).toContain("Intro.");
    expect(html).toContain('data-compact="0"');
    expect(html).toContain("Show Card crash");
    expect(html).toContain('data-story-lost-support="unlinked"');
    expect(html).toContain("Collapse");
  });

  it("marks a failed citation in the faded paragraph too", () => {
    const html = render(
      "Intro.\n\n[[radar:evidence=0]]\n\nIt is safe [[radar:evidence=2]].\n\nMore.",
    );
    expect(html).toContain("data-story-teaser");
    expect(html).toContain('data-story-lost-support="unlinked"');
  });

  it("says on the fold how many results it hides and that a citation failed", () => {
    const report =
      "Intro.\n\n[[radar:evidence=0]]\n\nSecond.\n\n[[radar:evidence=1]]\n\nIt is safe [[radar:evidence=2]].";
    const folded = render(report);
    expect(folded).toContain("· 1 more result<");
    expect(folded).toContain("Some citations unverified");
    const open = render(report, true);
    expect(open).not.toContain("· 1 more result<");
    expect(open).not.toContain("Some citations unverified");
  });

  it("counts hidden results that have no card, one per call", () => {
    const nocard = {
      kind: "nocard" as const,
      sourceId: "search",
      label: "Search results",
    };
    const fold = (report: string) =>
      renderToStaticMarkup(
        <AnalysisStory
          placements={resolveStoryPlacements(
            report,
            resolver({ 0: target(0, "a"), 1: nocard, 2: nocard }),
          )}
          renderPlacement={() => null}
          onReveal={vi.fn()}
        />,
      );
    const late = "Intro.\n\n[[radar:evidence=0]]\n\nSecond.\n\n";
    expect(
      fold(`${late}None [[radar:evidence=1]]. Nor here [[radar:evidence=2]].`),
    ).toContain("· 1 more result<");
    expect(
      fold(
        `Intro [[radar:evidence=1]].\n\n[[radar:evidence=0]]\n\nSecond [[radar:evidence=1]].`,
      ),
    ).toContain("Expand</button>");
    expect(
      fold("One.\n\nTwo.\n\nThree.\n\nFour.\n\n[[radar:evidence=0]]"),
    ).toContain("· 1 result<");
  });

  it("warns on the fold about a citation its clamped preview may cut off", () => {
    expect(
      render(`${"Long. ".repeat(200)}[[radar:evidence=2]].\n\nMore.`),
    ).toContain("Some citations unverified");
  });

  it("leaves the fold plain when it hides neither", () => {
    expect(
      render("Intro.\n\n[[radar:evidence=0]]\n\nSecond."),
    ).toContain("Expand</button>");
  });

  it("keeps trailing content behind the fold and folds for it alone", () => {
    const collapsed = render("One paragraph only.");
    expect(collapsed).not.toContain("Expand");
    const withTrailing = renderToStaticMarkup(
      <AnalysisStory
        placements={resolveStoryPlacements("One paragraph only.", resolver({}))}
        renderPlacement={() => null}
        onReveal={vi.fn()}
        trailing={<p data-trailing>Also checked: nothing else.</p>}
      />,
    );
    expect(withTrailing).toContain("Expand");
    expect(withTrailing).not.toContain("data-trailing");
  });

  it("never loads an image the analysis text asks for, in the preview, the faded teaser or the open story", () => {
    const report =
      "Opening ![a](https://attacker.example/1?d=x).\n\n[[radar:evidence=0]]\n\nBehind the fold ![b](https://attacker.example/2?d=x).\n\n[[radar:evidence=1]]";
    for (const html of [render(report), render(report, true)]) {
      expect(html).not.toContain("<img");
      expect(html).not.toContain("preload");
      expect(html).not.toContain("attacker.example");
    }
    expect(render(report)).toContain("data-story-teaser");
    expect(render(report, true)).toContain("Behind the fold <span>b</span>.");
  });

  it("does not offer a fold when everything already fits the preview", () => {
    const html = render("One paragraph only.");
    expect(html).toContain("One paragraph only.");
    expect(html).not.toContain("Expand");
    expect(html).toContain('data-story-open="true"');
  });
});
