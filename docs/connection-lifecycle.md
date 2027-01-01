# Connection lifecycle

How Radar names the cluster connection it serves, and how a write is bound to the connection the browser tab is on.

## The guarantee

A bound write from a Radar tab runs against the connection the tab is on, or is refused before any Kubernetes work. In particular, a tab still showing cluster A after another tab switched Radar to B can't restart or scale B's same-named workload.

Bound writes are the routes wrapped with `bindWrite` in `internal/server/server.go`; `TestBoundWriteRoutesRefuseStaleConnection` walks every one. They are the workload, CronJob, Argo Workflow, resource (apply, update, delete), node, GitOps, Velero, CloudNativePG, Helm and CAPI connect actions, Diagnose run and turn starts, plus exec, file upload, debug containers and debug pods, port-forward start and the reachability probe test. Beyond the header check:
- **Drain** keeps running on the connection it was admitted to, even if Radar switches meanwhile. Exec and port-forward sessions watch the admission they started on and end when it retires. Pod and workload log streams end the same way, with a `connection_closed` notice and a clean `end`; one requested while no connection is admitted is refused.
- **Code that only has a context** (MCP tools, reachability) gets its clients from `k8s.ClientFromContext` / `DynamicClientFromContext`, which return the bound connection's clients when the request was admitted with one.
- **CloudNativePG** captures its clients and caches in one step and checks there that the connection is still the bound one (`k8s.StillBound`).
- **Helm** captures one connection for a release read or write. Namespace authorization, release Secrets, discovery, Flux ownership and live resource health come from that connection. Install, upgrade, rollback, uninstall and source association (including streaming requests) use the REST config captured at write admission. Editing a kubeconfig file while Radar runs takes effect for Helm on the next connection. Exec credentials and token files still refresh through client-go.
- **CAPI connect** takes its client snapshot, then checks that the admitted connection is still serving: a switch before the check is refused, and one after it can't change the snapshot.
- **Velero** checks the Velero server's state in the shared cache, which a switch completing mid-request could replace; the write itself stays on the admitted connection.
- **Diagnose** (the in-product agent) runs each turn on the connection it was admitted under. The agent's MCP calls carry that connection ID and are refused once it retires, and every run last admitted under it goes stale and takes no further turns: a reconnect can point the same context name at another cluster. Shutdown stops runs first, so they stay resumable after a restart.

External MCP callers name no connection. Each Helm write or preview uses the connection serving when the call starts. An uninstall confirmation also requires the admission that issued its preview, even after a reconnect under the same context name. Velero's download requests (run messages, contents, logs) aren't bound, except Download log, whose file outlives the tab. Nor are the Radar Cloud install routes; Start installs onto the connection prepare captured, which its review card names. An interrupted Helm action is not recovered.

**Only when Radar serves from a kubeconfig.** An in-cluster Radar can't change clusters (no kubeconfig contexts; CAPI connect is refused in-cluster), and during a rolling update two of its pods, each with its own IDs, answer the same browser. It publishes no ID and ignores one a request names; its writes still run on one captured set of clients.

## Connection identity

- **Admission.** When Radar starts serving a cluster (startup, a switch, Retry, auth recovery, a namespace rescope) it admits a connection with an ID `<bootNonce>-<n>`. IDs never repeat within a process, and the boot nonce keeps them distinct across restarts.
- **Retirement.** The point of no return of a switch, rescope, rebuild, auth demotion or shutdown clears the serving ID and closes that admission’s Done signal, which stops port-forward and exec sessions started under it. Pod and workload log streams that started under it end too, with a notice in the viewer that keeps the lines already shown; CloudNativePG log streams end when the connection operation is cancelled. Radar closes the retired integrations (Metrics, Argo CD, cost, traffic, Loki and Agent Substrate) and their forwards, then the connection’s forward manager, metrics history, dynamic informers and their PolicyReport index, typed informers, and timeline. Only the timeline waits: its store finishes writing before the next connection opens one, so a persistent store never has two writers on the same database or file, and closing a connection never touches a timeline store a later connection installed. Traffic flow streams end when their admission or traffic member closes. Between retirement and the next admission nothing is serving. Shutdown closes admissions and cancels ongoing connection operations.
- **Not health.** The ID says which connection was admitted, not whether its API server answers. Reachability is reported beside it (below) and never changes it.
- **Publication.** The ID is published as `connectionId` on `/api/connection`, the Retry result, SSE `connection_state` frames and the SSE initial snapshot.

The live update stream's change reader, deferred-sync watch and topology builds belong to the admission they run on. Only a tab that draws the graph (`?topology=1`) gets topology frames; every other tab gets `topology_status` in the same cycle, and the UI treats the first topology or `topology_status` frame after `context_changed` as the new cluster being ready (a switch the server finishes synchronously ends no other way). When a tab's stream parameters change on the same namespaces (entering or leaving Topology, view mode, policy effect), the UI hands the stream over: the new stream opens, the old one keeps delivering change events until the new one has sent its first status or graph frame and at least 3 s have passed, and the reconnect refetch is skipped. A namespace-filter change, a cluster switch, an error, a second handover during a drain, or a drain that cannot finish within 30 s is treated as a reconnect and refetches. On retirement, the reader and watch exit and unfinished topology builds are discarded. Clients stay subscribed. A switch, Retry or auth recovery sends `context_changed` only after the new connection is admitted and before the connected `connection_state` frame. A refused, stopped or failed switch sends no `context_changed`. Startup and namespace rescope also send none.

**Reachability.** Informers retry a dead endpoint silently and the cache keeps serving its last state, so each admission also checks its API server: `GET /version` every 15s (5s while checks fail, with jitter) — credential-free in kubeconfig mode (the same probe auth recovery uses, so it never runs an exec plugin), and authenticated with Radar's ServiceAccount bearer token over verified HTTPS when running in-cluster so it doesn't send `system:anonymous` requests. Any HTTP response counts as reachable except a gateway's 502, 503 or 504, which a proxy in front of the API server sends when its upstream is gone; a probe that couldn't be set up (an unreadable CA or token file) counts as neither. Two failed checks in a row, or a Helm request that failed in transport and a confirming check, set `apiUnreachableSince` on the status (`/api/connection`, the Retry result and SSE `connection_state` frames). The state stays `connected`, the ID and caches stay, and reads keep serving the last known state under a banner. Bound writes are refused with 503 `cluster_unavailable` before any Kubernetes work (after the connection check, so a stale tab still gets 409). The first check that gets an answer clears the field. Kubeconfig credential loss stays with the auth pipeline, which does change the state. The field is absent on an older Radar, which shows nothing.

The outage timestamp (`disconnectedAt`) starts when a context first reports disconnected. It carries through errors and connecting statuses for the same context, including retries. A connected status clears it. Changing contexts ends the previous context's outage and starts a fresh timestamp if the new context reports disconnected.

A first load, then a switch from A to B (`performContextSwitch` in `internal/k8s/context_manager.go`). IDs are a 10-character boot nonce and a counter that every admission in the process increments; the IDs below are examples. Startup installs a candidate and checks connectivity first; cache initialization starts only once that check passes, because each discovery, permission and list call runs the exec credential plugin again. It takes the operation gate for admission, so offline settings saves can complete while the caches warm up.

```mermaid
sequenceDiagram
  participant Tab
  participant Radar
  participant A as Cluster A
  participant B as Cluster B
  Note over Radar: start · nothing serving · writes get 503
  Radar->>A: install a candidate, probe, then build caches
  Radar->>Radar: admit K7QXM2RDTA-1
  Radar-->>Tab: connected A · K7QXM2RDTA-1
  Tab->>Radar: writes send X-Radar-Connection: K7QXM2RDTA-1
  Tab->>Radar: switch to B
  Radar->>B: 1. preflight: prepare B's clients, probe the API
  alt B fails preflight
    Radar-->>Tab: failed · nothing torn down · still K7QXM2RDTA-1
  else B passes
    Radar->>Radar: 2. cancel in-flight context operations and retire K7QXM2RDTA-1 ·<br/>writes get 503 · port-forwards, exec sessions & log streams end · Diagnose runs go stale
    Radar->>A: 3. close integration members, automatic forwards,<br/>metrics history, PolicyReport index and dynamic informers,<br/>typed informers, timeline
    Note over Radar: 4. install B’s candidate with prepared clients and its namespace scope ·<br/>fresh discovery, permissions, version and platform memos
    Radar->>B: 5. build timeline, ResourceCache + ResourceDiscovery,<br/>DynamicResourceCache, then metrics history
    opt build succeeds
      Radar->>Radar: 6. build integrations and attempt admission
    end
    alt admitted
      Radar->>Radar: 7. commit admission · clear per-user picks and cached state
      Radar-->>Tab: SSE context_changed for B
      Radar-->>Tab: SSE connection_state · connected B · K7QXM2RDTA-2
      Tab->>Tab: adopt K7QXM2RDTA-2, reset views
      Note over Tab,Radar: a tab still sending K7QXM2RDTA-1 gets 409 context_changed
    else open fails, is stopped or admission is refused
      Radar->>Radar: close B’s candidate
      Radar-->>Tab: disconnected B · no ID
    end
  end
```

Switching back to A admits `K7QXM2RDTA-3`, never `-1` again. After a restart the nonce changes (say `P4WNB7ZHQE-1`), so an ID from the previous process also gets 409. Every replacement installs a fresh candidate, including a rescope or in-cluster Retry that reuses the client bundle. `Current()` keeps the selected connection through opening, admission, a failed open or auth demotion. A closed selection keeps its identity and REST config for offline settings, Retry and auth recovery. Stop also drops the clients and discovery and requires an explicit cluster selection; a Retry after Stop gets 409 `switch_stopped`. Metrics, Argo CD, cost and currency, traffic, Agent Substrate, the Helm uninstall memo and the upgrade scan memo are available from the first request after admission. Backend checks and discovery can continue in the background. Reads already using a retired connection keep their captured memo.

Saving settings replaces the affected members on the same admission. A Metrics change also replaces cost and traffic because they use that metrics backend. Other members and the Helm memo retain their state. Agent Substrate reads its saved settings on each request and reconnects within the same member when they change. Radar cancels requests on replaced members and stops their automatic forwards as soon as the replacement is published.

Code: `internal/k8s/connection_state.go` (admission, retirement, publication), `internal/k8s/connection_binding.go` (capture).

## Binding

**Server** (`internal/server/connection_binding.go`):
- A bound write takes a pointer to the serving connection under the context-operation gate. It reads the ID, clients and discovery from that connection throughout the request, including discovery that finishes after admission.
- The request header `X-Radar-Connection` names the connection the caller is on. A different ID gets **409 `context_changed`**. No serving connection, or a context operation holding the lock, gets **503 `cluster_unavailable`** (retryable). No header: admitted against the current connection (API and MCP callers, older UIs). Both refusals say nothing was changed.

**Browser** (`web/src/api/connectionBinding.ts`):
- The tab keeps the latest connection ID it heard (status poll, SSE frame, Retry result) and `apiFetch` sends it on every request. Writes that can't use `apiFetch` send it themselves: the file upload's XHR sets the header, and the terminal adds `?connection=` to its WebSocket URL (`withConnectionParam`). A status with no ID (mid-switch) keeps the last one; the server refuses writes then anyway.
- Views reset whenever the tab finds itself connected to a different context, however it learns that: a `context_changed` refusal, an SSE frame, a Retry result, or the status poll (every 30s while connected, in background tabs too, and on focus).
- After a refusal, the toast says nothing was changed; the tab catches up on its next status poll or when it regains focus.
- A server without connection IDs (older or in-cluster Radar) publishes none, and the browser sends no header.

### Accepted gaps

The browser doesn't try to keep the ID in lockstep with what each view displays. That leaves short windows where a view still shows A while the tab already sends B's ID, for example a drawer's 300ms exit animation after a reset, or a status reply that arrives out of order. A write sent from such a view in that window runs on B. These windows are well under a second and need a click inside them, so Radar accepts them rather than ordering responses and tagging each view with the connection it shows. A tab that has been stale for longer (background, SSE dropped) still sends A's ID and is refused.

Also accepted:
- **A write arriving during shutdown** still runs on the connection the tab is on; admissions are closed first so nothing new is admitted.
- **Reads aren't bound.** A stale tab can display data from the new cluster before it resets; it can't write with it, since it still sends the old ID.
- **A context repointed to another cluster in the kubeconfig, then Retry,** keeps the same context name, so views refetch rather than reset; writes name the new connection from then on.
- **A host QueryClient that retries mutations** (Radar's own doesn't) could resend a refused restart after the tab adopted the new ID.

## Scenario checklist

Run these on major changes to connection, switching or binding code. **Live** scenarios use `scripts/connection-lifecycle-check.sh` against any two clusters you can write to, named by `CONTEXT_A` and `CONTEXT_B` (the radar-test EKS clusters by default; see the script's header for setup); **browser** scenarios use `scripts/connection-lifecycle-ui-check.mjs` against a Radar started on the same fixtures. Unit coverage is named where it exists.

| ID | Scenario | Expected | Live | Unit |
|----|----------|----------|------|------|
| L1 | Restart sent mid-switch by a tab still showing the old cluster | 503 `cluster_unavailable`, no write on either cluster | ✓ | `TestBoundWriteRefusedWhileNothingServes` |
| L1b | Same, with no connection header (API caller) | 503, no write | ✓ | same |
| L2 | Stale tab after the switch completed | 409 `context_changed`, no write | ✓ | `TestBoundWriteRefusesStaleConnection` |
| L2b | Current tab after the switch | 200, write on the new cluster only | ✓ | |
| L3 | A→B→A: the first A's ID after returning to A | 409, no write; IDs never repeat | ✓ | `TestBoundWriteRefusesStaleConnection`, `TestConnectionIdentityAdmitAndRetire` |
| L11 | Stale tab deletes a ConfigMap that exists, same-named, on both clusters | 409; kept on both | ✓ | `TestBoundWriteRoutesRefuseStaleConnection` |
| R1 | Each bound write route, through the router, with a stale ID | 409, no write on either cluster | | `TestBoundWriteRoutesRefuseStaleConnection` |
| — | Switch lands between admission and execution of a write | Write runs on the admitted cluster; the new one gets nothing | | `TestBoundRestartStaysOnAdmittedConnectionAcrossSwitch` (+ control `TestUnboundRestartFollowsTheSwitch`) |
| L4 | Status names the serving connection | `connectionId` set | ✓ | `TestConnectionIdentityAdmitAndRetire` |
| L5 | Status mid-switch | No serving ID, state `connecting` | ✓ | `TestConnectionIdentityAdmitAndRetire` |
| L6 | Unreachable target, failing exec plugin, stuck exec plugin | Refused before leaving; serving ID unchanged; old cluster still writable | ✓ | |
| L7 | Tracked switch with the first Pod list held 40s | Succeeds | ✓ | |
| L8 | ID from a previous Radar process | 409 | ✓ | |
| L9 | Same context name repointed to another cluster, then Retry | New ID; old ID 409; new ID writes to the new cluster | ✓ | |
| L10 | Stop during warm-up | Nothing serving; writes 503 | ✓ | |
| C1 | Work started on one connection (API discovery, a permission probe, a typed-cache build) finishes after a switch or rescope | Kept on its own connection, never served for the new one; `/api/capabilities` leaves `resources` unset rather than report it | | `TestLateDiscoveryStaysOnItsConnection`, `TestResetAllSubsystemsIsolatesInFlightPermissionProbe`, `TestNamespaceRescopeRetiresInFlightProbe`, `TestResetResourceCache_InvalidatesInFlightConstruction`, `TestCapabilitiesOmitsProbeResultAfterConnectionReplaced` |
| A1 | Credentials stop working while serving, then work again | 503 while demoted; serving again under a new ID; a write admitted before the demotion is refused | | `TestRuntimeAuthRecoveryReconnectsWhenCredentialsReturn`, `TestReadmissionKeepsTheSameConnection`, `TestAdmissionKeepsTheIDItWasCapturedUnder` |
| U1 | Browser: a tab with SSE and status frozen restarts from a stale drawer after another tab switched | Refused, message says nothing changed, no write on either cluster; the tab resets to the new cluster on its next status poll; the switching tab's restart writes the new cluster only | `connection-lifecycle-ui-check.mjs` | |
| I1 | In-cluster Radar | No ID published, a named connection ignored | ✓ (proxy auth) | `TestInClusterRadarBindsNoConnections` |
| B1 | Statuses naming IDs, then one with none (mid-switch); another API base | Sends the latest ID; keeps it through the gap; each base its own | | `connectionBinding.test.tsx` |
| B2 | Server publishes no ID (older or in-cluster Radar) | No header sent | | `connectionBinding.test.tsx` |
| B3 | Server refuses a stale restart | The server's "Nothing was changed" message reaches the user | U1 | `connectionBinding.test.tsx` |
| S1 | Rescope (`--namespace-scope`) | Success admits the new scope under a fresh ID. A failed open leaves nothing serving and restores the previous saved pin and runtime override. Retry opens the previous pin. | | `TestRescopeFailureKeepsPinAndOfflineProfileThroughRetry` |
| N1 | API server stops answering while serving: every connection reset, or a stall with sockets open | Within about 30s `apiUnreachableSince` is set, state stays connected with the same ID, writes 503 `cluster_unavailable`, the cache keeps serving; it clears on the first answered check and writes succeed | `faults.py` outage / stall (fault proxy) | `TestReachabilityFlagsAndClearsWithoutChangingTheConnection`, `TestReachabilityNeedsTwoFailuresInARow`, `TestBoundWriteRefusedWhileAPIUnreachable` |
| N2 | Checks after the admission retires, or across a re-admission | No checks after retire; a new admission starts unflagged | | `TestReachabilityStopsWhenTheAdmissionRetires`, `TestReachabilityFlagBelongsToOneAdmission` |
| N3 | A switch stalls past the discovery wait, then the network returns (no Retry) | Admitted with built-in kinds and flagged unreachable; after the network returns the flag clears and discovery refills | ✓ | |
| LS1 | A log stream is open when its connection retires | `connection_closed` notice, then `end`; lines kept, no error | ✓ | `TestPodLogStreamEndsWhenItsConnectionRetires`, `LogsViewer.test.tsx`, `WorkloadLogsViewer.notice.test.tsx` |
| LS2 | A log stream requested while no connection is admitted | Refused | | `TestPodLogStreamRefusedWithoutAnAdmittedConnection` |
| L10b | Retry after Stop | 409 `switch_stopped`; nothing reconnects | | `TestStopCommittedSwitchWhileWaitingForDiscovery` |
| S2 | Shutdown | No admission after shutdown begins | | `TestConnectionAdmissionsClosedAtShutdown` |

Not covered: a lost `context_changed` with no later status; a write right after N3, which can fail with `unknown resource kind` until discovery refills; and the unbound writes listed above.

