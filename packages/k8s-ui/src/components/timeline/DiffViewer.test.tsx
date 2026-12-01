import { renderToStaticMarkup } from "react-dom/server";
import { describe, expect, it } from "vitest";

import { DiffViewer } from "./DiffViewer";

describe("DiffViewer", () => {
  it("labels added, removed, and changed values without relying on color", () => {
    const html = renderToStaticMarkup(
      <DiffViewer
        diff={{
          summary: "Three fields changed",
          fields: [
            { path: "spec.added", oldValue: null, newValue: "on" },
            { path: "spec.removed", oldValue: "on", newValue: null },
            { path: "spec.changed", oldValue: "v1", newValue: "v2" },
          ],
        }}
      />,
    );

    expect(html).toContain("Added value:");
    expect(html).toContain("Removed value:");
    expect(html).toContain("Old value:");
    expect(html).toContain("New value:");
  });

  it("renders values kept out of the feed as a badge, not as struck-through text", () => {
    const html = renderToStaticMarkup(
      <DiffViewer
        diff={{
          summary: "pod template annotation checksum/config changed",
          fields: [
            { path: "spec.template.metadata.annotations[checksum/config]", oldValue: "(value hidden)", newValue: "(value hidden)" },
            { path: "spec.template.metadata.annotations[example.com/new]", oldValue: null, newValue: "(set)" },
            { path: "spec.template.metadata.annotations[example.com/old]", oldValue: "(set)", newValue: null },
            { path: "spec.template.spec.affinity", oldValue: "changed", newValue: "changed" },
          ],
        }}
      />,
    );

    expect(html).not.toContain("line-through");
    expect(html).not.toContain("(value hidden)");
    expect(html).not.toContain("(set)");
    expect(html.match(/value hidden/g)).toHaveLength(4);
    expect(html).toContain("Set");
    expect(html).toContain("Removed");
  });

  it("names key changes instead of striking through an unchanged key list", () => {
    const html = renderToStaticMarkup(
      <DiffViewer
        diff={{
          summary: "data modified keys: [password]",
          fields: [{ path: "data (modified keys)", oldValue: ["password"], newValue: ["password"] }],
        }}
      />,
    );
    expect(html).toContain("keys changed: <span class=\"font-mono\">password</span>");
    expect(html).not.toContain("line-through");
    expect(html).not.toContain("Old value:");
  });

  it("merges added, removed and modified key lists of one field into one row", () => {
    const html = renderToStaticMarkup(
      <DiffViewer
        diff={{
          summary: "",
          fields: [
            { path: "data (added keys)", oldValue: null, newValue: ["token"] },
            { path: "data (removed keys)", oldValue: ["old"], newValue: null },
            { path: "data (modified keys)", oldValue: ["a", "b"], newValue: ["a", "b"] },
            { path: "stringData (added keys)", oldValue: null, newValue: ["extra"] },
            { path: "type", oldValue: "Opaque", newValue: "kubernetes.io/tls" },
          ],
        }}
      />,
    );
    expect(html.match(/>data</g)).toHaveLength(1);
    expect(html).toMatch(/keys changed: <span[^>]*>a, b<\/span>.*added: <span[^>]*>token<\/span>.*removed: <span[^>]*>old<\/span>/);
    expect(html).toContain(">stringData<");
    expect(html).toContain("added: <span class=\"font-mono\">extra</span>");
    // Ordinary fields keep the old→new rendering.
    expect(html).toContain("Old value:");
    expect(html).toContain("kubernetes.io/tls");
  });

  it("shows a key whose entries were only reordered as order changed, not as changed", () => {
    const html = renderToStaticMarkup(
      <DiffViewer
        diff={{
          summary: "",
          fields: [
            { path: "data (modified keys)", oldValue: ["hosts", "password"], newValue: ["hosts", "password"] },
            { path: "data (reordered keys)", oldValue: ["hosts"], newValue: ["hosts"] },
          ],
        }}
      />,
    );
    expect(html.match(/>data</g)).toHaveLength(1);
    expect(html).toContain("keys changed: <span class=\"font-mono\">password</span>");
    expect(html).toContain("order changed: <span class=\"font-mono\">hosts</span>");
    expect(html).not.toContain("Old value:");
  });

  it("keeps the old→new rendering when a key-list path does not carry a list", () => {
    const html = renderToStaticMarkup(
      <DiffViewer diff={{ summary: "", fields: [{ path: "data (modified keys)", oldValue: "x", newValue: "y" }] }} />,
    );
    expect(html).toContain("Old value:");
    expect(html).not.toContain("keys changed");
  });

  it("renders a running-code field as the change badge, labelled with its container", () => {
    const html = renderToStaticMarkup(
      <DiffViewer
        diff={{
          summary: "api: acme/api 3f2a1bc → 9e01d7a",
          fields: [
            {
              path: "running.api",
              oldValue: [
                { digest: "ghcr.io/acme/api@sha256:" + "a".repeat(64), repository: { value: "https://github.com/acme/api", from: "oci-label" }, revision: { value: "3f2a1bc" + "0".repeat(33), from: "oci-label" } },
                { digest: "ghcr.io/acme/api@sha256:" + "c".repeat(64), unknown: "no_source_metadata" },
              ],
              newValue: { digest: "ghcr.io/acme/api@sha256:" + "b".repeat(64), repository: { value: "https://github.com/acme/api", from: "provenance" }, revision: { value: "9e01d7a" + "0".repeat(33), from: "provenance" }, setBy: { manager: "argocd-controller" } },
            },
          ],
        }}
      />,
    );

    expect(html).toContain("Running code · <span class=\"font-mono\">api</span>");
    expect(html).not.toContain(">running.api<");
    expect(html).toContain("data-code-change-badge");
    expect(html).toContain(">3f2a1bc<");
    expect(html).toContain(">+1<");
    expect(html).toContain(">9e01d7a<");
    expect(html).toContain("acme/api");
    expect(html).toContain("image set by Argo CD");
    // Expanded, every old side is named; the unknown one says why.
    expect(html).toContain("<li>Old image 3f2a1bc</li>");
    expect(html).toContain("<li>Old image cccccccccccc: image doesn&#x27;t record its commit</li>");
    expect(html).not.toContain("{&quot;digest");
    expect(html).not.toContain("Old value:");
  });

  it("shows a tag-only side as an unverified tag and says why in words", () => {
    const html = renderToStaticMarkup(
      <DiffViewer
        diff={{
          summary: "api: 8d2a797 → tag 3bddd44 (unverified)",
          fields: [
            {
              path: "running.api",
              oldValue: { digest: "ghcr.io/acme/api@sha256:" + "a".repeat(64), revision: { value: "8d2a797" + "0".repeat(33), from: "provenance" } },
              newValue: { digest: "ghcr.io/acme/api@sha256:" + "b".repeat(64), revisionCandidate: { value: "3bddd44", from: "image-tag" }, unknown: "rate_limited" },
            },
          ],
        }}
      />,
    );

    expect(html).toContain(">tag 3bddd44<");
    // The registry failure is the actionable reason, as in the Environments panel.
    expect(html).toContain("New image: registry rate-limited");
    expect(html).not.toContain("Old image:");
  });

  it("shows a suspect commit as unverified and drops a suspect repository", () => {
    const html = renderToStaticMarkup(
      <DiffViewer
        diff={{
          summary: "",
          fields: [
            {
              path: "running.app",
              oldValue: [{
                digest: "r@sha256:" + "a".repeat(64),
                repository: { value: "https://github.com/base/img", from: "oci-label", suspect: "may_be_inherited" },
                revision: { value: "abcdef1" + "0".repeat(33), from: "oci-label", suspect: "may_be_inherited" },
              }],
              newValue: {
                digest: "r@sha256:" + "b".repeat(64),
                repository: { value: "https://github.com/acme/api", from: "provenance" },
                revision: { value: "9e01d7a" + "0".repeat(33), from: "provenance" },
              },
            },
          ],
        }}
      />,
    );
    expect(html).toContain(">abcdef1?<");
    expect(html).not.toContain("base/img");
    expect(html).toContain(">9e01d7a<");
    expect(html).toContain("Old image: commit label may come from the base image");
  });

  it("adds digests when both sides read the same (an unpaired commit, a re-pushed tag, a rebuild)", () => {
    const unpaired = (hex: string) => ({
      digest: "r@sha256:" + hex.repeat(64),
      revision: { value: "abcdef1" + "0".repeat(33), from: "oci-label", suspect: "unpaired" },
    });
    let html = renderToStaticMarkup(
      <DiffViewer diff={{ summary: "", fields: [{ path: "running.app", oldValue: [unpaired("a")], newValue: unpaired("b") }] }} />,
    );
    expect(html).toContain("abcdef1? · aaaaaaaaaaaa");
    expect(html).toContain("abcdef1? · bbbbbbbbbbbb");

    const tagged = (hex: string) => ({ digest: "r@sha256:" + hex.repeat(64), revisionCandidate: { value: "3bddd44", from: "image-tag" } });
    html = renderToStaticMarkup(
      <DiffViewer diff={{ summary: "", fields: [{ path: "running.app", oldValue: [tagged("a")], newValue: tagged("b") }] }} />,
    );
    expect(html).toContain("tag 3bddd44 · aaaaaaaaaaaa");
    expect(html).toContain("tag 3bddd44 · bbbbbbbbbbbb");

    const rebuilt = (hex: string) => ({
      digest: "ghcr.io/acme/api@sha256:" + hex.repeat(64),
      repository: { value: "https://github.com/acme/api", from: "oci-label" },
      revision: { value: "3f2a1bc" + "0".repeat(33), from: "oci-label" },
    });
    html = renderToStaticMarkup(
      <DiffViewer diff={{ summary: "", fields: [{ path: "running.api", oldValue: [rebuilt("a")], newValue: rebuilt("b") }] }} />,
    );
    expect(html).toContain("3f2a1bc · aaaaaaaaaaaa");
    expect(html).toContain("3f2a1bc · bbbbbbbbbbbb");
    expect(html).not.toContain("Compare");
  });

  it("names a side rebuilt from ReplicaSet history by its image tag", () => {
    const html = renderToStaticMarkup(
      <DiffViewer
        diff={{
          summary: "api: v41 → v42 (from ReplicaSet history)",
          fields: [
            {
              path: "running.api",
              oldValue: [{ digest: "", image: "ghcr.io/acme/api:v41", unknown: "not_resolved" }],
              newValue: { digest: "", image: "ghcr.io/acme/api:v42", unknown: "not_resolved", transition: "started", reconstructed: true },
            },
          ],
        }}
      />,
    );
    expect(html).toContain(">v41<");
    expect(html).toContain(">v42<");
    expect(html).toContain("from ReplicaSet history");
    expect(html).toContain("New image: commit wasn&#x27;t read when the change was recorded");
  });
});
