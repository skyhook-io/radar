# @skyhook-io/radar-app

Radar's web UI, shared by the OSS binary and Radar Hub.

This package is source-only — it ships TypeScript + TSX files under `src/`. Consumers need a bundler that transpiles TSX (Vite, Next.js, esbuild, etc.).

## Install

```sh
npm install @skyhook-io/radar-app
```

Peer deps: `react >=19`, `react-dom >=19`, `react-router-dom >=7`, `@tanstack/react-query >=5`, `@skyhook-io/k8s-ui >=1.25.0`, plus `clsx`, `tailwind-merge`, `lucide-react`, `@xyflow/react`, `elkjs`.

## Use

```tsx
import { RadarApp, setApiBase, setAuthHeadersProvider } from '@skyhook-io/radar-app';
import '@skyhook-io/radar-app/style.css';

setAuthHeadersProvider(() => ({ Authorization: `Bearer ${myToken()}` }));

export function ClusterPage({ clusterId }: { clusterId: string }) {
  return (
    <RadarApp
      apiBase={`/c/${clusterId}/api`}
      basename={`/c/${clusterId}`}
      navSlots={{
        embedded: true,
      }}
    />
  );
}
```

See `RadarAppProps` + `NavCustomization` in the type declarations for the full surface.

## Embedding notes

When `navSlots.embedded` is true, Radar sizes itself to the host container (`height: 100%`) instead of owning the browser viewport. Mount it inside a container with a definite height so the host chrome owns the page scrollbar.

Embedded mode renders only the active view. Radar Hub owns the sidebar, top bar, cluster selector, and navigation. `onClusterLoadStateChange` supplies the loading status for Hub's top bar.

Pass `navSlots.disabledFeatures` (`Array<'cost' | 'capacity' | 'checks' | 'traffic'>`) to turn off features for the current user in embedded mode:

- Home omits the matching cards, rows, and links (`cost`: Cost card; `capacity`: Capacity card; `checks`: Audit card, Vulnerabilities row, and Upgrade impact link; `traffic`: Live Traffic card).
- When `'cost'` is disabled, Applications omits its Cost tab, while a workload's `cost` tab keeps its tab id (`?tab=cost`), is labelled `"Rightsizing"`, and renders only the rightsizing panel without OpenCost figures.
- In-app routes for a disabled feature (`/cost`, `/capacity*`, `/checks*`, `/audit`, `/traffic`) render a `"Not available"` empty state instead of fetching (`/cost/rightsizing` remains available).
- `disabledFeatures` can change at any time; the app hides the features on the next render without a remount. Search and raw resource reads are not affected by `disabledFeatures`.

The package can be newer than the Radar it talks to. Features that need a newer Radar show an inline "needs Radar vX or newer" note instead of an error. Radar decides this from the `features` block of `/api/capabilities`, or from the Radar's version when it predates a flag. Pass `radarVersion` so Radar can skip those calls before `/api/version-check` answers. Pass `onRequestRadarUpgrade` to run your own upgrade flow from the note's "Upgrade Radar" button. Without it, the note links to the upgrade instructions.

Investigation Findings show whether an issue-linked investigation's original issue is still detected only when you pass `originalIssueRecovery`. Set it when your backend serves `GET {apiBase}/diagnose/runs/{id}/original-issue`. Without it, Findings makes no such request and does not hold back Apply on it.

## Tailwind

Radar uses Tailwind v4 classes throughout. Your app's Tailwind config must scan Radar's source:

```js
// tailwind.config.js or equivalent
content: [
  './src/**/*.{ts,tsx}',
  './node_modules/@skyhook-io/radar-app/src/**/*.{ts,tsx}',
  './node_modules/@skyhook-io/k8s-ui/src/**/*.{ts,tsx}',
],
```

## Runtime config

Host apps can override Radar's runtime behavior without passing props:

- `setApiBase(url)` — base URL for REST/SSE/WS requests. Default `/api`.
- `setBasename(value)` — React Router basename. Default `''`.
- `setAuthHeadersProvider(fn)` — returns headers (e.g. `Authorization`) to attach to every request.
- `setCredentialsMode(mode)` — fetch credentials mode (`same-origin` | `include` | `omit`).

Call these before mounting `<RadarApp>`.

## Fleet rightsizing

An embedded host may return its cluster-scoped fleet URL from
`navSlots.fleetTakeoverHref('rightsizing', search)`. The search string comes from
the nested router so the host can carry the current namespace selection. The
Cost tab link and direct `/cost/rightsizing` bookmarks honor the takeover.
Standalone Radar keeps its local scan. Set `navSlots.rightsizingProviderStatus` when the host advertises `fleet_rightsizing`, so embedded Metrics and Cost can tell a missing provider response from a Hub version that predates provider selection. `RightsizingScanResponse`,
`RightsizingScanWorkload`, and `PrometheusRightsizing` are exported types for
the existing scan and workload reads. A scan starts with an explicit POST;
GET retrieves a retained scan and returns JSON null before the first scan.

## Resource list responses

New Radar instances advertise `features.resourceReadCoverage` and return `{items, coverage, kind, group}` for resource lists, with `columns`/`cells` when table mode is requested. `coverage` describes the scope the answer covers, what Radar read of it, and coded gaps; namespace sets are `{count, names?}`, listing every member or none, and a gap's set may instead be `{"extent": "all"}` or `{"extent": "unknown"}`. A failed read answers `{error, error_code, coverage?}`. Lists fail when there is no usable inventory: nothing readable, an oversized result, or a changed connection. Partial lists with loading gaps refetch with 5s, 10s, 20s, then 30s delays; complete coverage or a changed query resets the backoff.

Hosts making their own requests can call `normalizeResourceList(body)` from this package. It reads the body by its shape, so it needs no capabilities: a bare array or a table envelope without `coverage` (an older instance) produces `coverage.status: 'unknown'`, which cannot establish absence. The adapter returns `{items, coverage, printerTable}`. `fetchResourceList(kind, options)` uses Radar's configured API base/authentication and applies a server list budget, which older instances ignore.


### Cross-cluster Sveltos attribution

Embedded hosts can pass `navSlots.crossClusterManagers` to look up Sveltos delivery evidence for a resource the user is viewing. The callback accepts `CrossClusterManagerRef` and returns `CrossClusterManager[]`. A native release is requested as `helm.sh/HelmRelease`. A resource can also be requested by its Kubernetes group and kind with its Sveltos ownership annotations. The host supplies profile URLs and limits answers to evidence the caller can view. Radar renders the result in the release or resource header and passes profile links to `navSlots.onHostNavigate` when supplied.

`CrossClusterManager.match` accepts `exact`, `inferred`, and `annotated`. See the [Sveltos destination identity rules](../docs/sveltos.md#destination-identity).

### GitOps detail route resolution

Embedded hosts that own fleet-scoped Sveltos detail routes (such as Radar Hub's `/gitops/detail/<clusterId>/...`) can pass an optional `navSlots.resolveGitOpsDetailRoute?: (target: SveltosDetailRouteTarget) => string` callback. Import `SveltosDetailRouteTarget` from `@skyhook-io/k8s-ui`. It carries `{ kind, group, namespace?, name, target? }`. When present, `target` uses `<sveltos|capi>/<namespace>/<name>` in both browser URLs and API requests.

`resolveGitOpsDetailRoute` applies to Sveltos targets only (`ClusterProfile`, `Profile`, `SveltosCluster`, and Cluster API `Cluster`). When provided, Sveltos "Open in GitOps" header links, profile ↔ cluster cross-links, Sveltos topology clicks, Sveltos issue jumps, and Sveltos owner jumps resolve through `resolveGitOpsDetailRoute` and hand the returned URL to `navSlots.onHostNavigate` (or `window.location.assign` if `onHostNavigate` is omitted). Argo CD and Flux links, topology clicks, owner jumps, and Issue jumps keep Radar's shipped routes and `ai-run`/namespace context. When omitted, standalone Radar falls back to its built-in GitOps detail routes.
