// @vitest-environment jsdom
//
// Applying a reviewed edit can be refused because the resource changed after
// the review. The review then refreshes against the latest version and says
// so, once. That notice belongs to one attempt: a retry that fails for another
// reason shows its own error.
import { act } from "react";
import { createRoot, type Root } from "react-dom/client";
import { afterEach, beforeEach, expect, it, vi } from "vitest";
import { SecretRevealProvider } from "./SecretReveal";
import { resourceToYaml } from "../../utils/yaml";

let latestOnChange: ((v: string) => void) | undefined;

vi.mock("../ui/YamlEditor", async () => {
  const { useEffect } = await import("react");
  return {
    YamlEditor: ({
      value,
      onChange,
    }: {
      value?: string;
      onChange?: (v: string) => void;
    }) => {
      latestOnChange = onChange;
      return <div data-testid="yaml-editor" data-value={value ?? ""} />;
    },
    YamlDiffEditor: ({
      onReadyChange,
    }: {
      onReadyChange?: (ready: boolean) => void;
    }) => {
      useEffect(() => onReadyChange?.(true), [onReadyChange]);
      return <div />;
    },
  };
});

const { EditableYamlView, yamlDraftKey } = await import("./EditableYamlView");

vi.stubGlobal("IS_REACT_ACT_ENVIRONMENT", true);
vi.stubGlobal(
  "ResizeObserver",
  class {
    observe() {}
    unobserve() {}
    disconnect() {}
  },
);
let root: Root;
let host: HTMLDivElement;
beforeEach(() => {
  latestOnChange = undefined;
  localStorage.clear();
  sessionStorage.clear();
  host = document.createElement("div");
  document.body.appendChild(host);
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
});

const resource = { kind: "ConfigMap", namespace: "shop", name: "app" };
const data = {
  apiVersion: "v1",
  kind: "ConfigMap",
  metadata: { name: "app", namespace: "shop" },
  data: { a: "1" },
};
const reviewed = (rv: string) => ({
  documents: [
    {
      index: 0,
      kind: "ConfigMap",
      name: "app",
      namespace: "shop",
      status: "accepted" as const,
      action: "update" as const,
      reviewedResourceVersion: rv,
    },
  ],
  nonAtomic: false,
});

function render(props: {
  onSave: () => Promise<void>;
  onPreview: () => Promise<ReturnType<typeof reviewed>>;
  saveError?: string | null;
}) {
  act(() =>
    root.render(
      <EditableYamlView
        resource={resource as never}
        data={data}
        onCopy={() => {}}
        copied={false}
        onSave={props.onSave}
        onPreview={props.onPreview}
        saveError={props.saveError ?? null}
      />,
    ),
  );
}

const click = async (label: RegExp) => {
  const b = [...document.querySelectorAll("button")].find((x) =>
    label.test(x.textContent ?? ""),
  );
  if (!b) throw new Error(`no button ${label} in ${document.body.textContent}`);
  await act(async () => {
    b.click();
    await new Promise((r) => setTimeout(r, 0));
  });
};
const text = () => document.body.textContent ?? "";

it("says the resource changed after review, and only for the attempt that found it", async () => {
  const onPreview = vi
    .fn()
    .mockResolvedValueOnce(reviewed("1")) // the review
    .mockResolvedValueOnce(reviewed("2")) // refresh after the conflict: a newer version
    .mockRejectedValueOnce(new Error("preview unavailable")); // refresh after the second failure
  const onSave = vi
    .fn()
    .mockRejectedValueOnce(new Error("conflict"))
    .mockRejectedValueOnce(new Error("forbidden"));
  render({ onSave, onPreview });

  await click(/^Edit$/);
  await click(/Review changes/);
  await click(/Apply reviewed changes/);
  render({
    onSave,
    onPreview,
    saveError:
      "resource changed after review; review the latest version before applying",
  });
  expect(text()).toContain("This resource changed after your review");
  expect(text()).not.toContain("review the latest version before applying");

  await click(/Apply reviewed changes/);
  render({
    onSave,
    onPreview,
    saveError: "forbidden: cannot patch configmaps",
  });
  expect(text()).not.toContain("This resource changed after your review");
  expect(text()).toContain("forbidden: cannot patch configmaps");
  expect(onSave).toHaveBeenCalledTimes(2);
  expect(onPreview).toHaveBeenCalledTimes(3);
});

it("says nothing extra when the refreshed review found the same version", async () => {
  const onPreview = vi.fn().mockResolvedValue(reviewed("1"));
  const onSave = vi.fn().mockRejectedValueOnce(new Error("webhook denied"));
  render({ onSave, onPreview });
  await click(/^Edit$/);
  await click(/Review changes/);
  await click(/Apply reviewed changes/);
  render({
    onSave,
    onPreview,
    saveError: "admission webhook denied the request",
  });
  expect(text()).not.toContain("This resource changed after your review");
  expect(text()).toContain("admission webhook denied the request");
  expect(onPreview).toHaveBeenCalledTimes(2);
});

it("doesn't call a deleted resource changed", async () => {
  const gone = {
    documents: [
      {
        index: 0,
        kind: "ConfigMap",
        name: "app",
        namespace: "shop",
        status: "rejected" as const,
        message: 'configmaps "app" not found',
      },
    ],
    nonAtomic: false,
  };
  const onPreview = vi
    .fn()
    .mockResolvedValueOnce(reviewed("1"))
    .mockResolvedValueOnce(gone);
  const onSave = vi.fn().mockRejectedValueOnce(new Error("not found"));
  render({ onSave, onPreview });
  await click(/^Edit$/);
  await click(/Review changes/);
  await click(/Apply reviewed changes/);
  render({ onSave, onPreview, saveError: 'configmaps "app" not found' });
  expect(text()).not.toContain("This resource changed after your review");
  expect(text()).toContain('configmaps "app" not found');
});

it("doesn't call a switched cluster a changed resource", async () => {
  const onPreview = vi
    .fn()
    .mockResolvedValueOnce({ ...reviewed("1"), context: "kind-a" })
    .mockResolvedValueOnce({ ...reviewed("2"), context: "kind-b" });
  const onSave = vi.fn().mockRejectedValueOnce(new Error("cluster changed"));
  render({ onSave, onPreview });
  await click(/^Edit$/);
  await click(/Review changes/);
  await click(/Apply reviewed changes/);
  render({
    onSave,
    onPreview,
    saveError: "the active cluster changed after review",
  });
  expect(text()).not.toContain("This resource changed after your review");
  expect(text()).toContain("the active cluster changed after review");
});

it("ignores an earlier attempt's refresh that lands after a newer attempt", async () => {
  let finishFirstRefresh: (v: ReturnType<typeof reviewed>) => void = () => {};
  const onPreview = vi
    .fn()
    .mockResolvedValueOnce(reviewed("1"))
    .mockReturnValueOnce(
      new Promise<ReturnType<typeof reviewed>>((r) => {
        finishFirstRefresh = r;
      }),
    )
    .mockRejectedValueOnce(new Error("preview unavailable"));
  const onSave = vi
    .fn()
    .mockRejectedValueOnce(new Error("conflict"))
    .mockRejectedValueOnce(new Error("forbidden"));
  render({ onSave, onPreview });
  await click(/^Edit$/);
  await click(/Review changes/);
  await click(/Apply reviewed changes/);
  await click(/Apply reviewed changes/);
  await act(async () => {
    finishFirstRefresh(reviewed("2"));
    await new Promise((r) => setTimeout(r, 0));
  });
  render({
    onSave,
    onPreview,
    saveError: "forbidden: cannot patch configmaps",
  });
  expect(text()).not.toContain("This resource changed after your review");
  expect(text()).toContain("forbidden: cannot patch configmaps");
});

it("drops a refresh from an apply made before going back to a newer review", async () => {
  let finishFirstRefresh: (v: ReturnType<typeof reviewed>) => void = () => {};
  const onPreview = vi
    .fn()
    .mockResolvedValueOnce(reviewed("1"))
    .mockReturnValueOnce(
      new Promise<ReturnType<typeof reviewed>>((r) => {
        finishFirstRefresh = r;
      }),
    )
    .mockResolvedValueOnce(reviewed("3"));
  const onSave = vi
    .fn()
    .mockRejectedValueOnce(new Error("conflict"))
    .mockResolvedValueOnce(undefined);
  render({ onSave, onPreview });
  await click(/^Edit$/);
  await click(/Review changes/);
  await click(/Apply reviewed changes/);
  await click(/Back to edit/);
  await click(/Review changes/);
  await act(async () => {
    finishFirstRefresh(reviewed("2"));
    await new Promise((r) => setTimeout(r, 0));
  });
  expect(text()).not.toContain("This resource changed after your review");
  await click(/Apply reviewed changes/);
  expect(onSave).toHaveBeenLastCalledWith(
    expect.objectContaining({ reviewedResourceVersion: "3" }),
  );
});

it("uses the accent token for a generic ConfigMap Edit control", () => {
  render({ onSave: async () => {}, onPreview: async () => reviewed("1") });
  const edit = [...host.querySelectorAll("button")].find((b) => b.textContent?.trim() === "Edit")!;
  expect(edit.classList.contains("text-accent-text")).toBe(true);
  expect(edit.className).not.toContain("text-blue-");
});


it("keeps the SSA omission caveat in a direct editor save with a known paused baseline", () => {
  const target = { kind: "TaskBucket", namespace: "shop", name: "archive" };
  const baseline = { apiVersion: "example.test/v1", kind: "TaskBucket", metadata: { name: "archive", namespace: "shop", uid: "bucket-1", annotations: { "crossplane.io/paused": "true" } }, spec: { providerConfigRef: { name: "default" } } };
  const key = yamlDraftKey("cluster-a", target, baseline)!;
  sessionStorage.setItem(key, "apiVersion: example.test/v1\nkind: TaskBucket\nmetadata:\n  name: archive\n  namespace: shop\nspec:\n  providerConfigRef:\n    name: default\n");
  act(() => root.render(<EditableYamlView resource={target as never} data={baseline} draftScope="cluster-a" onCopy={() => {}} copied={false} onSave={async () => {}} />));
  expect(text()).toContain("Pause affects reconciliation");
  expect(text()).toContain("Omitting crossplane.io/paused from server-side apply YAML does not guarantee removing a live pause");
});

it("does not carry a paused baseline to a different API group in a direct editor save", async () => {
  const target = { kind: "TaskBucket", namespace: "shop", name: "archive" };
  const baseline = { apiVersion: "example.test/v1", kind: "TaskBucket", metadata: { name: "archive", namespace: "shop", uid: "bucket-1", annotations: { "crossplane.io/paused": "true" } }, spec: { providerConfigRef: { name: "default" } } };
  const yaml = "apiVersion: another.example.test/v1\nkind: TaskBucket\nmetadata:\n  name: archive\n  namespace: shop\nspec: {}\n";
  const onSave = vi.fn(async () => {});
  const key = yamlDraftKey("cluster-a", target, baseline)!;
  sessionStorage.setItem(key, yaml);
  act(() => root.render(<EditableYamlView resource={target as never} data={baseline} draftScope="cluster-a" onCopy={() => {}} copied={false} onSave={onSave} />));
  expect(text()).not.toContain("Pause affects reconciliation");
  expect(text()).not.toContain("Existing pause state is unknown");
  await click(/^Save$/);
  expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ kind: "TaskBucket", namespace: "shop", name: "archive", yaml }));
});

it("does not infer annotation omission before the first direct-edit debounce settles", () => {
  vi.useFakeTimers();
  try {
    const target = { kind: "TaskBucket", namespace: "shop", name: "archive" };
    const baseline = { apiVersion: "example.test/v1", kind: "TaskBucket", metadata: { name: "archive", namespace: "shop", annotations: { "crossplane.io/paused": "true" } }, spec: { providerConfigRef: { name: "default" } } };
    act(() => root.render(<EditableYamlView resource={target as never} data={baseline} onCopy={() => {}} copied={false} onSave={async () => {}} />));
    const edit = [...host.querySelectorAll("button")].find(button => button.textContent?.trim() === "Edit")!;
    act(() => edit.click());
    expect(text()).not.toContain("Omitting crossplane.io/paused");
    expect(text()).not.toContain("does not guarantee removing a live pause");
    act(() => vi.advanceTimersByTime(200));
    expect(text()).toContain("Pause affects reconciliation");
    expect(text()).not.toContain("Omitting crossplane.io/paused");
    expect(text()).not.toContain("does not guarantee removing a live pause");
  } finally {
    vi.useRealTimers();
  }
});


it("retains raw acknowledged ref-less pause evidence through editor and status-free review", async () => {
  const target = { kind: "TaskClaim", namespace: "shop", name: "ref-less" };
  const raw = { apiVersion: "example.test/v1", kind: "TaskClaim", metadata: { name: "ref-less", namespace: "shop", annotations: { "crossplane.io/paused": "true" } }, spec: {}, status: { conditions: [{ type: "Synced", status: "False", reason: "ReconcilePaused" }] } };
  const clean = resourceToYaml(raw);
  expect(clean).not.toContain("status:");
  expect(clean).not.toContain("ReconcilePaused");
  const onPreview = vi.fn(async () => ({ documents: [{ index: 0, status: "accepted" as const, action: "update" as const, baselineYaml: clean, predictedYaml: clean, reviewedResourceVersion: "1" }], nonAtomic: false }));
  act(() => root.render(<EditableYamlView resource={target as never} data={raw} onCopy={() => {}} copied={false} onSave={async () => {}} onPreview={onPreview} />));
  await click(/^Edit$/);
  await click(/Review changes/);
  expect(text()).toContain("Pause affects reconciliation");
  expect(text()).toContain("Server preview keeps the pause request on TaskClaim shop/ref-less");
  expect(onPreview).toHaveBeenCalledWith(expect.objectContaining({ yaml: clean }));
  expect(raw.status.conditions[0].reason).toBe("ReconcilePaused");
});

it("drops revealed YAML when policy blocks access to the same Secret revision", async () => {
  const reveal = vi.fn().mockResolvedValue({ password: btoa("test") });
  const secret = {
    ...data, kind: "Secret", data: { password: null },
    metadata: { ...data.metadata, uid: "db", resourceVersion: "4" },
  };
  const blocked = { error_code: "radar_ceiling", error: "Secret access disabled in this namespace" };
  const renderSecret = (withheld?: typeof blocked) => act(() => root.render(
    <SecretRevealProvider value={reveal}>
      <EditableYamlView resource={{ ...resource, kind: "secrets" } as never} data={secret} onCopy={vi.fn()} copied={false} onSave={vi.fn()} secretValuesWithheld={withheld} />
    </SecretRevealProvider>
  ));
  renderSecret();
  await click(/Reveal full YAML/);
  expect(text()).toContain("Hide values");
  renderSecret(blocked);
  expect(text()).toContain(blocked.error);
  expect(text()).toContain("<hidden>");
  expect(text()).not.toMatch(/Reveal full YAML|Hide values|Edit|Download|Copy|dGVzdA==/);
  renderSecret();
  expect(text()).toContain("Reveal full YAML");
  expect(reveal).toHaveBeenCalledTimes(1);
});

it("requires a full reveal before editing Secret YAML and never stores a draft", async () => {
  const reveal = vi.fn().mockResolvedValue({ password: btoa("test") });
  const secret = {
    ...data, kind: "Secret", data: { password: null },
    metadata: { ...data.metadata, uid: "db", resourceVersion: "4" },
  };
  const target = { ...resource, kind: "secrets" };
  act(() => root.render(
    <SecretRevealProvider value={reveal}>
      <EditableYamlView resource={target as never} data={secret} onCopy={vi.fn()} copied={false} onSave={vi.fn()} />
    </SecretRevealProvider>
  ));
  expect(host.textContent).toContain("<hidden>");
  expect(host.textContent).not.toMatch(/Edit|Download|Copy/);
  expect(reveal).not.toHaveBeenCalled();
  await click(/Reveal full YAML/);
  expect(reveal).toHaveBeenCalledWith(secret.metadata, { all: true }, expect.any(AbortSignal));
  await click(/Edit/);
  expect(sessionStorage.length).toBe(0);
  await click(/Hide values/);
  expect(host.textContent).toContain("<hidden>");
  expect(host.textContent).not.toContain(btoa("test"));
});

it("prevents a newer review from overwriting a rotated Secret", async () => {
  const secret = {
    ...data, kind: "Secret", data: { password: null },
    metadata: { ...data.metadata, uid: "db", resourceVersion: "4" },
  };
  const save = vi.fn();
  act(() => root.render(
    <SecretRevealProvider value={async () => ({ password: btoa("old") })}>
      <EditableYamlView resource={{ ...resource, kind: "secrets" } as never}
        data={secret} onCopy={vi.fn()} copied={false} onSave={save}
        onPreview={async () => reviewed("5")} />
    </SecretRevealProvider>
  ));
  await click(/Reveal full YAML/);
  await click(/^Edit$/);
  await click(/Review changes/);
  expect(text()).toContain("Secret changed");
  expect(text()).not.toContain("Apply reviewed changes");
  expect(save).not.toHaveBeenCalled();
});

const editorValue = () =>
  host.querySelector('[data-testid="yaml-editor"]')?.getAttribute("data-value") ?? null;

const editText = async (yaml: string) => {
  await act(async () => {
    latestOnChange?.(yaml);
    await new Promise((r) => setTimeout(r, 0));
  });
};

it("isolates drafts across clusters, remounts cleanly on switch, and restores with a notice on return", async () => {
  const cmA = {
    apiVersion: "v1",
    kind: "ConfigMap",
    metadata: { name: "app-settings", namespace: "shop", uid: "uid-a" },
    data: { cluster: "a" },
  };
  const cmB = {
    apiVersion: "v1",
    kind: "ConfigMap",
    metadata: { name: "app-settings", namespace: "shop", uid: "uid-b" },
    data: { cluster: "b" },
  };
  const target = { kind: "configmaps", namespace: "shop", name: "app-settings" };
  const renderView = (draftScope: string, obj: typeof cmA) =>
    act(() =>
      root.render(
        <EditableYamlView
          resource={target as never}
          data={obj}
          draftScope={draftScope}
          onCopy={() => {}}
          copied={false}
          onSave={async () => {}}
        />,
      ),
    );

  renderView('["/api","cluster-a"]', cmA);
  await click(/^Edit$/);
  await editText("apiVersion: v1\nkind: ConfigMap\ndata:\n  cluster: edited-a\n");
  expect(host.querySelector('[role="status"]')).toBeNull();

  // Switching cluster while mounted opens cluster B cleanly without losing A's draft.
  renderView('["/api","cluster-b"]', cmB);
  expect(editorValue()).toBeNull();
  expect(text()).not.toContain("Restored an unsaved draft");

  renderView('["/api","cluster-a"]', cmA);
  expect(editorValue()).toContain("edited-a");
  expect(host.querySelector('[role="status"]')?.textContent).toContain("Restored an unsaved draft");

  await click(/^Cancel$/);
  expect(editorValue()).toBeNull();
  expect(sessionStorage.length).toBe(0);
});

it("keeps drafts separate for kinds sharing a plural across two API groups", async () => {
  const batchJob = {
    apiVersion: "batch/v1",
    kind: "Job",
    metadata: { name: "nightly", namespace: "shop", uid: "uid-same" },
  };
  const customJob = {
    apiVersion: "custom.example.com/v1",
    kind: "Job",
    metadata: { name: "nightly", namespace: "shop", uid: "uid-same" },
  };
  const scope = '["/api","cluster-a"]';

  act(() =>
    root.render(
      <EditableYamlView
        resource={{ kind: "jobs", group: "batch", namespace: "shop", name: "nightly" } as never}
        data={batchJob}
        draftScope={scope}
        onCopy={() => {}}
        copied={false}
        onSave={async () => {}}
      />,
    ),
  );
  await click(/^Edit$/);
  await editText("apiVersion: batch/v1\nkind: Job\n# batch draft\n");

  act(() =>
    root.render(
      <EditableYamlView
        resource={{ kind: "jobs", group: "custom.example.com", namespace: "shop", name: "nightly" } as never}
        data={customJob}
        draftScope={scope}
        onCopy={() => {}}
        copied={false}
        onSave={async () => {}}
      />,
    ),
  );
  expect(editorValue()).toBeNull();
  expect(text()).not.toContain("Restored an unsaved draft");
});

it("starts clean when an object is deleted and recreated with the same name and a new UID", async () => {
  const target = { kind: "configmaps", namespace: "shop", name: "app-settings" };
  const original = {
    apiVersion: "v1",
    kind: "ConfigMap",
    metadata: { name: "app-settings", namespace: "shop", uid: "uid-1" },
  };
  const replacement = {
    ...original,
    metadata: { ...original.metadata, uid: "uid-2" },
  };
  const scope = '["/api","cluster-a"]';

  act(() =>
    root.render(
      <EditableYamlView
        resource={target as never}
        data={original}
        draftScope={scope}
        onCopy={() => {}}
        copied={false}
        onSave={async () => {}}
      />,
    ),
  );
  await click(/^Edit$/);
  await editText("apiVersion: v1\nkind: ConfigMap\n# old uid draft\n");

  act(() =>
    root.render(
      <EditableYamlView
        resource={target as never}
        data={replacement}
        draftScope={scope}
        onCopy={() => {}}
        copied={false}
        onSave={async () => {}}
      />,
    ),
  );
  expect(editorValue()).toBeNull();
  expect(text()).not.toContain("Restored an unsaved draft");
});

it("does not store or restore without cluster scope or UID, and restores once scope arrives", async () => {
  const target = { kind: "configmaps", namespace: "shop", name: "app-settings" };
  const obj = {
    apiVersion: "v1",
    kind: "ConfigMap",
    metadata: { name: "app-settings", namespace: "shop", uid: "uid-1" },
  };
  const scope = '["/api","cluster-a"]';
  const key = yamlDraftKey(scope, target, obj)!;
  sessionStorage.setItem(key, "apiVersion: v1\nkind: ConfigMap\n# saved before reload\n");

  // Cluster identity not known yet on mount: nothing restored and draft stays intact.
  act(() =>
    root.render(
      <EditableYamlView
        resource={target as never}
        data={obj}
        draftScope={undefined}
        onCopy={() => {}}
        copied={false}
        onSave={async () => {}}
      />,
    ),
  );
  expect(editorValue()).toBeNull();
  expect(sessionStorage.getItem(key)).toContain("saved before reload");

  // Once cluster scope arrives, the editor remounts and restores the draft with the notice.
  act(() =>
    root.render(
      <EditableYamlView
        resource={target as never}
        data={obj}
        draftScope={scope}
        onCopy={() => {}}
        copied={false}
        onSave={async () => {}}
      />,
    ),
  );
  expect(editorValue()).toContain("saved before reload");
  expect(host.querySelector('[role="status"]')?.textContent).toContain("Restored an unsaved draft");

  // Without a UID, editing never writes to sessionStorage.
  sessionStorage.clear();
  act(() =>
    root.render(
      <EditableYamlView
        resource={target as never}
        data={{ apiVersion: "v1", kind: "ConfigMap", metadata: { name: "app-settings", namespace: "shop" } }}
        draftScope={scope}
        onCopy={() => {}}
        copied={false}
        onSave={async () => {}}
      />,
    ),
  );
  await click(/^Edit$/);
  await editText("apiVersion: v1\nkind: ConfigMap\n# no uid\n");
  expect(sessionStorage.length).toBe(0);
});

it("ignores legacy unscoped keys and keeps read-only mode from restoring or deleting drafts", async () => {
  const target = { kind: "configmaps", namespace: "shop", name: "app-settings" };
  const obj = {
    apiVersion: "v1",
    kind: "ConfigMap",
    metadata: { name: "app-settings", namespace: "shop", uid: "uid-1" },
  };
  const scope = '["/api","cluster-a"]';
  sessionStorage.setItem("radar_yaml_draft:configmaps/shop/app-settings", "legacy: true\n");

  act(() =>
    root.render(
      <EditableYamlView
        resource={target as never}
        data={obj}
        draftScope={scope}
        onCopy={() => {}}
        copied={false}
        onSave={async () => {}}
      />,
    ),
  );
  expect(editorValue()).toBeNull();
  expect(text()).not.toContain("Restored an unsaved draft");

  // Fresh read-only mount neither restores nor deletes an existing scoped draft.
  act(() => root.unmount());
  root = createRoot(host);
  const scopedKey = yamlDraftKey(scope, target, obj)!;
  sessionStorage.setItem(scopedKey, "apiVersion: v1\nkind: ConfigMap\n# keep me\n");
  act(() =>
    root.render(
      <EditableYamlView
        resource={target as never}
        data={obj}
        draftScope={scope}
        readOnly
        onCopy={() => {}}
        copied={false}
        onSave={async () => {}}
      />,
    ),
  );
  expect(editorValue()).toBeNull();
  expect(sessionStorage.getItem(scopedKey)).toContain("keep me");
});

it("sends a restored draft through normal review, clears it on save, and never stores Secrets", async () => {
  const target = { kind: "configmaps", namespace: "shop", name: "app" };
  const obj = {
    apiVersion: "v1",
    kind: "ConfigMap",
    metadata: { name: "app", namespace: "shop", uid: "uid-1" },
    data: { a: "1" },
  };
  const scope = '["/api","cluster-a"]';
  const draftYaml = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: app\n  namespace: shop\ndata:\n  a: '2'\n";
  const key = yamlDraftKey(scope, target, obj)!;
  sessionStorage.setItem(key, draftYaml);

  const onPreview = vi.fn().mockResolvedValue(reviewed("1"));
  const onSave = vi.fn().mockResolvedValue(undefined);
  act(() =>
    root.render(
      <EditableYamlView
        resource={target as never}
        data={obj}
        draftScope={scope}
        onCopy={() => {}}
        copied={false}
        onSave={onSave}
        onPreview={onPreview}
      />,
    ),
  );
  expect(host.querySelector('[role="status"]')?.textContent).toContain("Restored an unsaved draft");

  await click(/Review changes/);
  expect(onPreview).toHaveBeenCalledWith(expect.objectContaining({ yaml: draftYaml, mode: "update" }));
  await click(/Apply reviewed changes/);
  expect(onSave).toHaveBeenCalledWith(expect.objectContaining({ yaml: draftYaml, reviewedResourceVersion: "1" }));
  expect(sessionStorage.getItem(key)).toBeNull();

  // Unmasked v1 Secret with scope and UID still never stores a draft.
  const secret = {
    apiVersion: "v1",
    kind: "Secret",
    metadata: { name: "creds", namespace: "shop", uid: "sec-1" },
    data: { token: "YWJj" },
  };
  expect(yamlDraftKey(scope, { kind: "secrets", namespace: "shop", name: "creds" }, secret)).toBeNull();
  act(() =>
    root.render(
      <EditableYamlView
        resource={{ kind: "secrets", namespace: "shop", name: "creds" } as never}
        data={secret}
        draftScope={scope}
        onCopy={() => {}}
        copied={false}
        onSave={async () => {}}
      />,
    ),
  );
  await click(/^Edit$/);
  await editText("apiVersion: v1\nkind: Secret\ndata:\n  token: ZGVm\n");
  expect(sessionStorage.length).toBe(0);
});
