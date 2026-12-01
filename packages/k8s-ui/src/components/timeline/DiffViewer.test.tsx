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

  it("renders running-code sides as repository and short commit", () => {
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
              newValue: { digest: "ghcr.io/acme/api@sha256:" + "b".repeat(64), repository: { value: "https://github.com/acme/api", from: "provenance" }, revision: { value: "9e01d7a" + "0".repeat(33), from: "provenance" } },
            },
          ],
        }}
      />,
    );

    expect(html).toContain("acme/api 3f2a1bc, sha256:cccccccccccc (commit unknown)");
    expect(html).toContain("acme/api 9e01d7a");
    expect(html).not.toContain("{&quot;digest");
  });

  it("shows a tag-only side as an unverified tag, not as an unknown commit", () => {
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

    expect(html).toContain("tag 3bddd44 (unverified)");
    expect(html).not.toContain("(commit unknown)");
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
    expect(html).toContain("abcdef1 (unverified)");
    expect(html).not.toContain("base/img");
    expect(html).toContain("acme/api 9e01d7a");
  });

  it("shows an unpaired commit as unverified on both sides, with digests", () => {
    const side = (hex: string) => ({
      digest: "r@sha256:" + hex.repeat(64),
      revision: { value: "abcdef1" + "0".repeat(33), from: "oci-label", suspect: "unpaired" },
    });
    const html = renderToStaticMarkup(
      <DiffViewer diff={{ summary: "", fields: [{ path: "running.app", oldValue: [side("a")], newValue: side("b") }] }} />,
    );
    expect(html).toContain("abcdef1 (unverified) (sha256:aaaaaaaaaaaa)");
    expect(html).toContain("abcdef1 (unverified) (sha256:bbbbbbbbbbbb)");
  });

  it("names the image of a side rebuilt from ReplicaSet history that has no digest", () => {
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
    expect(html).toContain("ghcr.io/acme/api:v41 (commit unknown)");
    expect(html).toContain("ghcr.io/acme/api:v42 (commit unknown)");
  });

  it("shows digests when a tag was re-pushed to a different image", () => {
    const side = (hex: string) => ({ digest: "r@sha256:" + hex.repeat(64), revisionCandidate: { value: "3bddd44", from: "image-tag" } });
    const html = renderToStaticMarkup(
      <DiffViewer diff={{ summary: "", fields: [{ path: "running.app", oldValue: [side("a")], newValue: side("b") }] }} />,
    );
    expect(html).toContain("tag 3bddd44 (unverified) (sha256:aaaaaaaaaaaa)");
    expect(html).toContain("tag 3bddd44 (unverified) (sha256:bbbbbbbbbbbb)");
  });

  it("includes short digests when old and new running-code sides share repo and commit", () => {
    const html = renderToStaticMarkup(
      <DiffViewer
        diff={{
          summary: "api: acme/api 3f2a1bc rebuilt (sha256:aaaaaaaaaaaa → sha256:bbbbbbbbbbbb)",
          fields: [
            {
              path: "running.api",
              oldValue: [
                {
                  digest: "ghcr.io/acme/api@sha256:" + "a".repeat(64),
                  repository: { value: "https://github.com/acme/api", from: "oci-label" },
                  revision: { value: "3f2a1bc" + "0".repeat(33), from: "oci-label" },
                },
              ],
              newValue: {
                digest: "ghcr.io/acme/api@sha256:" + "b".repeat(64),
                repository: { value: "https://github.com/acme/api", from: "oci-label" },
                revision: { value: "3f2a1bc" + "0".repeat(33), from: "oci-label" },
              },
            },
          ],
        }}
      />,
    );

    expect(html).toContain("acme/api 3f2a1bc (sha256:aaaaaaaaaaaa)");
    expect(html).toContain("acme/api 3f2a1bc (sha256:bbbbbbbbbbbb)");
  });

  it("does not conflate different forges with the same owner/repo and commit as a rebuild", () => {
    const html = renderToStaticMarkup(
      <DiffViewer
        diff={{
          summary: "",
          fields: [
            {
              path: "running.api",
              oldValue: [
                {
                  digest: "ghcr.io/acme/api@sha256:" + "a".repeat(64),
                  repository: { value: "https://github.com/acme/api", from: "oci-label" },
                  revision: { value: "3f2a1bc" + "0".repeat(33), from: "oci-label" },
                },
              ],
              newValue: {
                digest: "registry.gitlab.com/acme/api@sha256:" + "b".repeat(64),
                repository: { value: "https://gitlab.com/acme/api", from: "oci-label" },
                revision: { value: "3f2a1bc" + "0".repeat(33), from: "oci-label" },
              },
            },
          ],
        }}
      />,
    );

    expect(html).toContain("github.com/acme/api 3f2a1bc");
    expect(html).toContain("gitlab.com/acme/api 3f2a1bc");
    expect(html).not.toContain("(sha256:aaaaaaaaaaaa)");
    expect(html).not.toContain("(sha256:bbbbbbbbbbbb)");
  });
});
