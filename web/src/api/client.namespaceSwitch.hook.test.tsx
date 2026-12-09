// @vitest-environment jsdom
import { act, useEffect, useState } from "react";
import { createRoot } from "react-dom/client";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { BrowserRouter, NavigationType, useNavigationType, useNavigate, useSearchParams } from "react-router-dom";
import { afterEach, expect, it, vi } from "vitest";
import { hasNewerPendingNamespaceSwitch, useNamespaceScope, useNamespaceSwitchSettledGen, useSetActiveNamespace } from "./client";
import { namespacesFromSearch, writeViewParams } from "../utils/navigation";
import { readTabPick, writeTabPick } from "../utils/namespacePick";

(globalThis as { IS_REACT_ACT_ENVIRONMENT?: boolean }).IS_REACT_ACT_ENVIRONMENT = true;

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

// The server already reports the requested pick, but the POST never answers.
async function timedOutSwitch(cacheScoped: boolean) {
  vi.useFakeTimers();
  const scope = { actives: ["team-a"], kubeconfigNamespace: "", mode: "namespace", accessibleNamespaces: ["team-a"], deniedNamespaces: [], authoritative: true, canClearNamespace: true, cacheScoped };
  const calls: string[] = [];
  vi.stubGlobal("fetch", vi.fn((url: string, init?: RequestInit) => {
    calls.push(`${init?.method ?? "GET"} ${new URL(url, "http://radar").pathname}`);
    if (init?.method === "POST") {
      return new Promise((_, reject) => init.signal?.addEventListener("abort", () => reject(Object.assign(new Error("aborted"), { name: "AbortError" }))));
    }
    return Promise.resolve(new Response(JSON.stringify(scope), { status: 200, headers: { "Content-Type": "application/json" } }));
  }));
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["namespace-scope"], { ...scope, actives: [] });
  let mutate!: ReturnType<typeof useSetActiveNamespace>["mutateAsync"];
  function Probe() {
    mutate = useSetActiveNamespace().mutateAsync;
    return null;
  }
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>));
  const outcome = mutate({ namespaces: ["team-a"] }).then(() => "applied", (error: Error) => error.message);
  await vi.advanceTimersByTimeAsync(cacheScoped ? 120_000 : 15_000);
  const result = { outcome: await outcome, calls };
  act(() => root.unmount());
  client.clear();
  return result;
}

it("accepts a timed-out view-filter switch the server applied", async () => {
  const { outcome, calls } = await timedOutSwitch(false);
  expect(outcome).toBe("applied");
  expect(calls).toContain("GET /api/cluster/namespace-scope");
});

it("keeps a timed-out rescope an error even when the scope already names its target", async () => {
  const { outcome, calls } = await timedOutSwitch(true);
  expect(outcome).toMatch(/rescope timed out/);
  expect(calls).not.toContain("GET /api/cluster/namespace-scope");
});

const tabScope = { actives: [] as string[], context: "ctx-a", kubeconfigNamespace: "", mode: "cluster-wide", accessibleNamespaces: ["team-a", "team-b"], deniedNamespaces: [], authoritative: true, canClearNamespace: true, cacheScoped: false, namespaceRescope: false };

// Each POST answers when its gate opens, with the server's stored pick after
// the write, which another tab may already have changed.
function serveSwitches(serverActives: () => string[]) {
  const gates: Array<() => void> = [];
  vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => {
    const body = () => new Response(JSON.stringify({ ...tabScope, actives: serverActives() }), { status: 200, headers: { "Content-Type": "application/json" } });
    if (init?.method !== "POST") return Promise.resolve(body());
    return new Promise<Response>(resolve => gates.push(() => resolve(body())));
  }));
  return gates;
}

function mountSwitcher(client: QueryClient) {
  let mutate!: ReturnType<typeof useSetActiveNamespace>["mutateAsync"];
  function Probe() {
    mutate = useSetActiveNamespace().mutateAsync;
    return null;
  }
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>));
  return { mutate: (namespaces: string[]) => mutate({ namespaces }), unmount: () => act(() => root.unmount()) };
}

it("records the pick this tab asked for, not the one another tab stored meanwhile", async () => {
  sessionStorage.clear();
  const gates = serveSwitches(() => ["team-b"]);
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["namespace-scope"], tabScope);
  const { mutate, unmount } = mountSwitcher(client);
  const done = mutate(["team-a", "team-a", ""]);
  await vi.waitFor(() => expect(gates).toHaveLength(1));
  gates[0]();
  await done;
  expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual(["team-a"]);
  expect(readTabPick("/api", "ctx-a")).toEqual(["team-a"]);
  unmount();
});

it("ignores a switch that answers after a newer one", async () => {
  sessionStorage.clear();
  const gates = serveSwitches(() => []);
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["namespace-scope"], tabScope);
  const { mutate, unmount } = mountSwitcher(client);
  const older = mutate(["team-b"]);
  const newer = mutate([]);
  await vi.waitFor(() => expect(gates).toHaveLength(2));
  gates[1]();
  await newer;
  gates[0]();
  await older;
  expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual([]);
  expect(readTabPick("/api", "ctx-a")).toEqual([]);
  unmount();
});

it("reconciles server-saved preference when a slower older POST overwrites a newer Back POST", async () => {
  sessionStorage.clear();
  let serverSaved: string[] = [];
  const gates: Array<() => void> = [];
  const postedBodies: string[][] = [];
  vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => {
    if (init?.method !== "POST") {
      return Promise.resolve(new Response(JSON.stringify({ ...tabScope, actives: serverSaved }), { status: 200, headers: { "Content-Type": "application/json" } }));
    }
    const parsed = JSON.parse(String(init.body ?? "{}")) as { namespaces?: string[] };
    const reqNs = parsed.namespaces ?? [];
    postedBodies.push(reqNs);
    // Gate the first two concurrent writes; immediately commit the 3rd reconciling write.
    if (postedBodies.length <= 2) {
      return new Promise<Response>((resolve) => gates.push(() => {
        serverSaved = reqNs;
        resolve(new Response(JSON.stringify({ ...tabScope, actives: serverSaved }), { status: 200, headers: { "Content-Type": "application/json" } }));
      }));
    }
    serverSaved = reqNs;
    return Promise.resolve(new Response(JSON.stringify({ ...tabScope, actives: serverSaved }), { status: 200, headers: { "Content-Type": "application/json" } }));
  }));
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["namespace-scope"], tabScope);
  const { mutate, unmount } = mountSwitcher(client);
  const drillDown = mutate(["ml"]);
  const backClear = mutate([]);
  await vi.waitFor(() => expect(gates).toHaveLength(2));
  // Back commits first, then the slow drill-down commits late and clobbers serverSaved to ["ml"].
  gates[1]();
  await backClear;
  expect(serverSaved).toEqual([]);
  gates[0]();
  await drillDown;
  // Reconciling write must restore serverSaved back to [] so a fresh tab inherits [].
  await vi.waitFor(() => expect(serverSaved).toEqual([]));
  expect(postedBodies).toEqual([["ml"], [], []]);
  expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual([]);
  unmount();
});

it("doesn't record a pick whose answer lands after a context switch", async () => {
  sessionStorage.clear();
  const gates = serveSwitches(() => []);
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["namespace-scope"], tabScope);
  const { mutate, unmount } = mountSwitcher(client);
  const done = mutate(["team-a"]);
  await vi.waitFor(() => expect(gates).toHaveLength(1));
  client.setQueryData(["namespace-scope"], { ...tabScope, context: "ctx-b" });
  gates[0]();
  await done;
  expect(client.getQueryData<{ context: string }>(["namespace-scope"])?.context).toBe("ctx-b");
  expect(readTabPick("/api", "ctx-a")).toBeUndefined();
  unmount();
});

it("drops a requested namespace the answer shows is gone", async () => {
  sessionStorage.clear();
  const gates = serveSwitches(() => ["team-a"]);
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  client.setQueryData(["namespace-scope"], tabScope);
  const { mutate, unmount } = mountSwitcher(client);
  const done = mutate(["team-a", "deleted-meanwhile"]);
  await vi.waitFor(() => expect(gates).toHaveLength(1));
  gates[0]();
  await done;
  expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual(["team-a"]);
  expect(readTabPick("/api", "ctx-a")).toEqual(["team-a"]);
  unmount();
});

// A tab with the scope query mounted, as App has it, so an error refetches.
function mountTab(client: QueryClient) {
  let mutate!: ReturnType<typeof useSetActiveNamespace>["mutateAsync"];
  function Probe() {
    useNamespaceScope();
    mutate = useSetActiveNamespace().mutateAsync;
    return null;
  }
  const root = createRoot(document.createElement("div"));
  act(() => root.render(<QueryClientProvider client={client}><Probe /></QueryClientProvider>));
  return { mutate: (namespaces: string[]) => mutate({ namespaces }), unmount: () => act(() => root.unmount()) };
}

const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { "Content-Type": "application/json" } });

it("keeps an accepted clear when a newer pick is refused", async () => {
  sessionStorage.clear();
  writeTabPick("/api", "ctx-a", ["team-a"]);
  let server = ["team-a"];
  let releaseClear!: () => void;
  vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => {
    if (init?.method !== "POST") return Promise.resolve(json({ ...tabScope, actives: server }));
    const { namespaces } = JSON.parse(String(init.body)) as { namespaces: string[] };
    if (namespaces.includes("secret-ns")) return Promise.resolve(json({ error: "no access to namespace secret-ns" }, 403));
    return new Promise<Response>(resolve => { releaseClear = () => { server = namespaces; resolve(json({ ...tabScope, actives: server })); }; });
  }));
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  const { mutate, unmount } = mountTab(client);
  await vi.waitFor(() => expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual(["team-a"]));
  const clear = mutate([]);
  await vi.waitFor(() => expect(releaseClear).toBeDefined());
  await mutate(["secret-ns"]).catch(() => undefined);
  releaseClear();
  await clear;
  await vi.waitFor(() => expect(client.isFetching()).toBe(0));
  expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual([]);
  expect(readTabPick("/api", "ctx-a")).toEqual([]);
  unmount();
});

it("keeps a switch the server applied when its answer is lost", async () => {
  sessionStorage.clear();
  writeTabPick("/api", "ctx-a", ["team-a"]);
  let server = ["team-a"];
  vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => {
    if (init?.method !== "POST") return Promise.resolve(json({ ...tabScope, actives: server }));
    server = (JSON.parse(String(init.body)) as { namespaces: string[] }).namespaces;
    return Promise.reject(new TypeError("Failed to fetch"));
  }));
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  const { mutate, unmount } = mountTab(client);
  await vi.waitFor(() => expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual(["team-a"]));
  await mutate(["team-b"]).catch(() => undefined);
  await vi.waitFor(() => expect(client.isFetching()).toBe(0));
  expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual(["team-b"]);
  expect(readTabPick("/api", "ctx-a")).toEqual(["team-b"]);
  unmount();
});

it("keeps a switch the server applied when its answer's body is lost", async () => {
  sessionStorage.clear();
  writeTabPick("/api", "ctx-a", ["team-a"]);
  let server = ["team-a"];
  vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => {
    if (init?.method !== "POST") return Promise.resolve(json({ ...tabScope, actives: server }));
    server = (JSON.parse(String(init.body)) as { namespaces: string[] }).namespaces;
    const body = new ReadableStream({ start(controller) { controller.error(new TypeError("network error")); } });
    return Promise.resolve(new Response(body, { status: 200, headers: { "Content-Type": "application/json" } }));
  }));
  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  const { mutate, unmount } = mountTab(client);
  await vi.waitFor(() => expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual(["team-a"]));
  await mutate(["team-b"]).catch(() => undefined);
  await vi.waitFor(() => expect(client.isFetching()).toBe(0));
  expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual(["team-b"]);
  expect(readTabPick("/api", "ctx-a")).toEqual(["team-b"]);
  unmount();
});

it("keeps restored URL after Back when an earlier namespace switch POST resolves late", async () => {
  sessionStorage.clear();
  window.history.replaceState(null, "", "/gpus");

  const deferred: Array<{ namespaces: string[]; resolve: () => void; rejectStatus: (status: number) => void }> = [];
  let serverActives: string[] = [];
  vi.stubGlobal("fetch", vi.fn((_url: string, init?: RequestInit) => {
    if (init?.method !== "POST") {
      return Promise.resolve(json({ ...tabScope, actives: serverActives }));
    }
    const { namespaces } = JSON.parse(String(init.body)) as { namespaces: string[] };
    return new Promise<Response>((resolve) => {
      deferred.push({
        namespaces,
        resolve: () => {
          serverActives = namespaces;
          resolve(json({ ...tabScope, actives: serverActives }));
        },
        rejectStatus: (status: number) => {
          resolve(json({ error: "forbidden" }, status));
        },
      });
    });
  }));

  let triggerNav!: (path: string, nextNs: string[]) => void;
  let triggerPickerMutate!: (nextNs: string[]) => void;

  // Mirrors App.tsx's scope-mirror, URL-write, and URL-sync effects using the real
  // useNamespaceScope / useSetActiveNamespace / hasNewerPendingNamespaceSwitch hooks.
  function ReconciliationProbe() {
    const [searchParams, setSearchParams] = useSearchParams();
    const navigate = useNavigate();
    const navigationType = useNavigationType();
    const [namespaces, setNamespaces] = useState<string[]>(() => namespacesFromSearch(searchParams));
    const namespacesKey = namespaces.join(",");
    const { data: namespaceScope } = useNamespaceScope();
    const setActiveNamespace = useSetActiveNamespace();
    const pickerSetActive = useSetActiveNamespace();

    triggerNav = (path, nextNamespaces) => {
      setNamespaces(nextNamespaces);
      setActiveNamespace.mutate({ namespaces: nextNamespaces });
      navigate(path);
    };
    triggerPickerMutate = (nextNamespaces) => {
      pickerSetActive.mutate({ namespaces: nextNamespaces });
    };

    const namespaceSwitchSettledGen = useNamespaceSwitchSettledGen();
    const scopeKey = namespaceScope ? [...namespaceScope.actives].sort().join(",") : null;
    useEffect(() => {
      if (!namespaceScope) return;
      const sortedScope = [...namespaceScope.actives].sort();
      const sortedState = [...namespaces].sort();
      const sameAsState = sortedScope.length === sortedState.length && sortedScope.every((ns, i) => ns === sortedState[i]);
      if (!sameAsState && !hasNewerPendingNamespaceSwitch()) {
        setNamespaces(namespaceScope.actives);
      }
      // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [namespaceScope, scopeKey, namespaceSwitchSettledGen]);

    useEffect(() => {
      if (navigationType === NavigationType.Pop) return;
      const params = new URLSearchParams(window.location.search);
      writeViewParams(params, namespaces, null);
      if (params.toString() !== new URLSearchParams(window.location.search).toString()) {
        setSearchParams(params, { replace: true });
      }
      // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [namespacesKey, setSearchParams]);

    useEffect(() => {
      const urlNamespaces = namespacesFromSearch(searchParams);
      if (urlNamespaces.join(",") !== namespacesKey) {
        setNamespaces(urlNamespaces);
        if (namespaceScope) {
          const sortedURL = [...urlNamespaces].sort();
          const sortedScope = [...namespaceScope.actives].sort();
          const same = sortedURL.length === sortedScope.length && sortedURL.every((ns, i) => ns === sortedScope[i]);
          if (!same || hasNewerPendingNamespaceSwitch()) {
            setActiveNamespace.mutate({ namespaces: urlNamespaces });
          }
        }
      }
      // eslint-disable-next-line react-hooks/exhaustive-deps
    }, [searchParams]);

    return null;
  }

  const client = new QueryClient({ defaultOptions: { mutations: { retry: false } } });
  const root = createRoot(document.createElement("div"));
  act(() => {
    root.render(
      <QueryClientProvider client={client}>
        <BrowserRouter>
          <ReconciliationProbe />
        </BrowserRouter>
      </QueryClientProvider>,
    );
  });

  await vi.waitFor(() => expect(client.getQueryData(["namespace-scope"])).toBeDefined());

  // 1. Navigate from /gpus (all namespaces) to /gpus/workloads?namespaces=ml — POST #1 stays in flight.
  act(() => {
    triggerNav("/gpus/workloads?namespaces=ml", ["ml"]);
  });
  await vi.waitFor(() => expect(deferred).toHaveLength(1));
  expect(deferred[0].namespaces).toEqual(["ml"]);
  expect(window.location.pathname + window.location.search).toBe("/gpus/workloads?namespaces=ml");

  // 2. Press Back before POST #1 resolves -> Pop restores /gpus and must fire superseding POST #2 ([]).
  act(() => {
    window.history.back();
  });
  await vi.waitFor(() => expect(window.location.pathname + window.location.search).toBe("/gpus"));
  await vi.waitFor(() => expect(deferred).toHaveLength(2));
  expect(deferred[1].namespaces).toEqual([]);

  // 3. Even when POST #1 (["ml"]) resolves BEFORE POST #2 ([]), /gpus must NOT rewrite to ?namespaces=ml.
  act(() => {
    deferred[0].resolve();
  });
  await vi.waitFor(() => expect(hasNewerPendingNamespaceSwitch()).toBe(true));
  expect(window.location.pathname + window.location.search).toBe("/gpus");

  // 4. Resolve POST #2 ([]) -> settles cleanly at /gpus with empty scope.
  act(() => {
    deferred[1].resolve();
  });
  await vi.waitFor(() => expect(hasNewerPendingNamespaceSwitch()).toBe(false));
  expect(window.location.pathname + window.location.search).toBe("/gpus");
  expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual([]);

  // 5. Reverse completion order: drill-down starts POST #3 (["ml"]), then a newer
  //    picker selection starts POST #4 (["team-b"]) which succeeds FIRST while POST #3
  //    is still in flight. hasNewerPendingNamespaceSwitch() must immediately clear so
  //    App mirrors ["team-b"] right away, and late POST #3 must not overwrite it.
  act(() => {
    triggerNav("/gpus/workloads?namespaces=ml", ["ml"]);
  });
  await vi.waitFor(() => expect(deferred).toHaveLength(3));
  act(() => {
    // Simulate header picker mutation (POST #4) starting while POST #3 is still in flight;
    // picker does NOT touch App's local state directly — App must mirror via scope-mirror.
    triggerPickerMutate(["team-b"]);
  });
  await vi.waitFor(() => expect(deferred).toHaveLength(4));
  act(() => {
    deferred[3].resolve();
  });
  await vi.waitFor(() => expect(hasNewerPendingNamespaceSwitch()).toBe(false));
  await vi.waitFor(() => expect(window.location.pathname + window.location.search).toBe("/gpus/workloads?namespaces=team-b"));
  expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual(["team-b"]);

  // Late POST #3 arrives after POST #4 already applied -> must be dropped.
  act(() => {
    deferred[2].resolve();
  });
  await vi.waitFor(() => expect(client.getQueryData<{ actives: string[] }>(["namespace-scope"])?.actives).toEqual(["team-b"]));
  expect(window.location.pathname + window.location.search).toBe("/gpus/workloads?namespaces=team-b");

  // 6. Rejected newer switch after an older success with identical refetched scope:
  //    POST #5 (["team-a"]) starts, then optimistic POST #6 (["secret-ns"]) starts.
  //    POST #5 succeeds FIRST (cache becomes ["team-a"], skipped while POST #6 is pending).
  //    POST #6 fails 403 -> refetch returns the exact same ["team-a"] (structural sharing
  //    keeps reference unchanged), yet namespaceSwitchSettledGen must reconcile state & URL
  //    back to ["team-a"] so the rejected scope never sticks.
  act(() => {
    triggerNav("/gpus/workloads?namespaces=team-a", ["team-a"]);
  });
  await vi.waitFor(() => expect(deferred).toHaveLength(5));
  act(() => {
    triggerNav("/gpus/workloads?namespaces=secret-ns", ["secret-ns"]);
  });
  await vi.waitFor(() => expect(deferred).toHaveLength(6));
  act(() => {
    deferred[4].resolve();
  });
  await vi.waitFor(() => expect(hasNewerPendingNamespaceSwitch()).toBe(true));
  expect(window.location.pathname + window.location.search).toBe("/gpus/workloads?namespaces=secret-ns");
  act(() => {
    deferred[5].rejectStatus(403);
  });
  await vi.waitFor(() => expect(hasNewerPendingNamespaceSwitch()).toBe(false));
  await vi.waitFor(() => expect(window.location.pathname + window.location.search).toBe("/gpus/workloads?namespaces=team-a"));

  // 7. Rejected newer switch while an OLDER request is STILL in flight:
  //    POST #7 (["team-b"]) stays pending; optimistic POST #8 (["secret-ns"]) fails 403
  //    BEFORE POST #7 returns. Settlement must fire immediately on POST #8 so the
  //    refused scope rolls back right away without waiting for POST #7.
  act(() => {
    triggerNav("/gpus/workloads?namespaces=team-b", ["team-b"]);
  });
  await vi.waitFor(() => expect(deferred).toHaveLength(7));
  act(() => {
    triggerNav("/gpus/workloads?namespaces=secret-ns", ["secret-ns"]);
  });
  await vi.waitFor(() => expect(deferred).toHaveLength(8));
  act(() => {
    deferred[7].rejectStatus(403);
  });
  await vi.waitFor(() => expect(hasNewerPendingNamespaceSwitch()).toBe(false));
  await vi.waitFor(() => expect(window.location.pathname + window.location.search).toBe("/gpus/workloads?namespaces=team-a"));

  // When older POST #7 later succeeds, it cleanly applies ["team-b"].
  act(() => {
    deferred[6].resolve();
  });
  await vi.waitFor(() => expect(window.location.pathname + window.location.search).toBe("/gpus/workloads?namespaces=team-b"));

  act(() => root.unmount());
  client.clear();
});
