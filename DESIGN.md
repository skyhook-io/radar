# Design System

Radar's design system for AI coding agents. Read this before writing or modifying frontend code.

Source files: `packages/k8s-ui/src/theme/variables.css` (tokens), `tailwind-theme.css` (Tailwind mapping), `components.css` (shared classes), `Badge.tsx` (badge component + color definitions).

## 1. Visual Theme & Atmosphere

Cool, professional, data-dense. A barely-blue-tinted neutral palette — not generic gray, not flashy. Light mode defaults to cool off-white surfaces; dark mode to deep navy-black. The brand accent is a refined mid-blue (`#4A7CC9` light / `#6A9FE0` dark) — saturated enough to stand out, restrained enough for a tool you stare at all day. Information density is high (K8s dashboards), so the palette relies on subtle background layering and muted borders rather than heavy visual chrome.

**Key characteristics:**
- Light/dark via `light-dark()` CSS function + `.dark` class toggle
- Cool blue-gray tint in backgrounds and borders (not pure gray)
- Single brand accent color — no secondary brand colors
- DM Sans Variable for UI, DM Mono for code/terminal
- Rounder than Tailwind defaults (6px base, 14px cards/modals)
- Status communicated via emerald/amber/red/sky semantic colors

## 2. Color Palette & Roles

### Backgrounds
| Token | CSS Variable | Light | Dark | Use for |
|-------|-------------|-------|------|---------|
| `bg-theme-base` | `--bg-base` | `#F0F3F9` | `#050B14` | Page background, header, toolbar chrome |
| `bg-theme-surface` | `--bg-surface` | `#F8FBFE` | `#0E1A2C` | Panels: cards, tables, side panes, graph nodes |
| `bg-theme-raised` | `--bg-raised` | `#FFFFFF` | `#17253D` | Small things that float over the page: menus, popovers, dialogs, chart tooltips, canvas controls |
| `bg-theme-floating` | `--bg-floating` | `#FFFFFF` | `#2E4366` | A bar that floats over dense rows and must stand out from them, such as the table selection bar |
| `bg-theme-sheet` | `--bg-sheet` | = surface | = surface | Drawers and side sheets. `bg-theme-sheet-expanded` (= sheet) is a drawer opened to full page |
| `bg-theme-well` | `--bg-well` | `#F1F4F9` | `#0A1626` | A recessed area inside a panel or sheet: inner cards (`.card-inner`, `.card-inner-lg`), code and log blocks, inline code chips |
| `bg-theme-field` | `--bg-field` | = well | = well | Text inputs, selects and checkboxes drawn as wells |
| `bg-theme-elevated` | `--bg-elevated` | `#EBEFF6` | `#142238` | Fills inside a panel: inputs, chips, count badges, header strips, subtle hover fills. Never a floating surface |
| `bg-theme-hover` | `--bg-hover` | `#E1E7F2` | `#1F2F4A` | Hover states on interactive elements |
| `bg-theme-active` | `--bg-active` | `#D3DCEC` | `#283B59` tinted with brand | Active/pressed states |

### Text
| Token | CSS Variable | Light | Dark | Use for |
|-------|-------------|-------|------|---------|
| `text-theme-text-primary` | `--text-primary` | `#1A1C20` | `#F5F6F8` | Headings, primary content |
| `text-theme-text-secondary` | `--text-secondary` | `#555860` | `#D8DAE0` | Body text, descriptions |
| `text-theme-text-tertiary` | `--text-tertiary` | `#6B7080` | `#B0B5C0` | Placeholders, metadata, timestamps |
| `text-theme-text-disabled` | `--text-disabled` | `#A0A4AC` | `#6A7080` | Disabled states |
| `text-warning-text` | `--warning-text` | `#92400E` | `#FBBF24` | Warning or attention text on a plain background |

### Borders
| Token | CSS Variable | Light | Dark | Use for |
|-------|-------------|-------|------|---------|
| `border-theme-border` | `--border-default` | `#D8E0EE` | `#22304A` | Standard borders (cards, inputs, dividers) |
| `border-theme-border-light` | `--border-light` | `#CDD6E8` | `#2A3853` | Slightly heavier borders |
| `border-theme-border-subtle` | `--border-subtle` | `rgba(74,100,180,0.07)` | `rgba(255,255,255,0.04)` | Very subtle separators |

### Brand & Accent
| Token | CSS Variable | Light | Dark | Use for |
|-------|-------------|-------|------|---------|
| `bg-accent` / `text-accent` | `--accent` | `#4A7CC9` | `#6A9FE0` | Primary actions, active states, links |
| `bg-accent-light` | `--accent-light` | `#3B66A8` | `#8BB5EA` | Hover on accent elements |
| `bg-accent-muted` | `--accent-muted` | `rgba(74,124,201,0.12)` | `rgba(106,159,224,0.18)` | Subtle accent backgrounds |
| `text-accent-text` | `--accent-text` | `#3B66A8` | `#8BB5EA` | Accent-colored text |

Full brand scale: `--brand-50` (`#EBF2FA`) through `--brand-900` (`#1F365C`) in `variables.css`, available as `bg-skyhook-*` / `text-skyhook-*` utilities. It is the only place the hue is set: `--color-brand`, `--color-brand-light`, the accent, selection and glow tokens, the `skyhook-*` utilities and the topology focus ring all read from it. Never write a brand hex or `rgba(74, 124, 201, …)` elsewhere; mix from the scale (`color-mix(in srgb, var(--brand-600) 12%, transparent)`).

### Where each part of the look is set
One place each, so a change of look is a change there, not at every use:

| Part | Set in | Used by |
|---|---|---|
| Brand hue | `--brand-*` in `packages/k8s-ui/src/theme/variables.css` | Everything brand-coloured (above) |
| Text on a brand fill | `--on-brand` (`text-on-brand`) in `variables.css` | `.btn-brand`, current-step and count chips on `bg-accent` / `bg-skyhook-*` |
| Page drawings | The renderer given to `PageArtProvider` (`packages/k8s-ui/src/components/ui/PageArt.tsx`); none by default | `PageHeader` (`page` prop), `WorkspaceHeader`, `PageArtFrame` on headers with their own layout |
| Primary nav item states | `.nav-rail-item*` in `web/src/index.css` | `PrimaryNavRail` |
| Typeface of figures | `.num` in `components.css` | Counts and totals shown as figures (Home's counts and amounts) |
| Surfaces | `--bg-sidebar`, `--bg-base`, `--bg-surface`, `--bg-raised`, `--bg-floating`, `--bg-sheet`, `--bg-well`, `--bg-field`, `--bg-elevated` in `variables.css` | Each surface by its role (Backgrounds above) |
| Page floor decoration | `--canvas-decoration` in `variables.css` (`none` by default) | `.app-canvas` on the app shell |

New page headers use `PageHeader` with a `page`, or `WorkspaceHeader` for a workspace screen, so they get the page's drawing when there is one.

### Semantic Status
| Color | Variable | Hex | Use for |
|-------|----------|-----|---------|
| Success | `--color-success` | `#22C55E` | Healthy, running, active, ready |
| Warning | `--color-warning` | `#F59E0B` | Degraded, pending |
| Error | `--color-error` | `#EF4444` | Unhealthy, failed, crashloop |
| Info | `--color-info` | `#3B82F6` | Completed, informational |

A state someone chose on purpose, such as a suspended Flux object or Argo CD application, is neutral (sky), not a warning.

Crossplane’s declared reconciliation pause is neutral context alongside recorded readiness and independent errors. A requested operation that pause may defer, such as deletion cleanup, gets an inline warning.

### Selection/Highlight
| Token | CSS Variable | Use for |
|-------|-------------|---------|
| `.selection` | `--selection-bg` | Selected rows, items |
| `.selection-strong` | `--selection-bg-strong` | Strongly selected items |
| `.selection-text` | `--selection-text` | Text in selected items |
| `.selection-ring` | `--selection-border` | Box-shadow ring on selected items |

### Shadows
| Token | CSS Variable | Use for |
|-------|-------------|---------|
| `shadow-theme-sm` | `--shadow-sm` | Subtle elevation (buttons, small elements) |
| `shadow-theme-md` | `--shadow-md` | Medium elevation (cards, dropdowns) |
| `shadow-theme-lg` | `--shadow-lg` | High elevation (modals, popovers) |
| `shadow-drawer` | `--shadow-drawer` | Slide-out drawers |
| `shadow-floating` | `--shadow-floating` | A bar floating over dense rows; includes its own 1px edge, so no border |
| `shadow-glow-brand-sm` | `--glow-brand-sm` | Subtle brand glow |
| `shadow-glow-brand-md` | `--glow-brand-md` | Medium brand glow |

Dark mode overrides shadows with heavier values + subtle white inset borders.

## 3. Typography Rules

### Font Families
| Role | Family | Tailwind class |
|------|--------|---------------|
| UI text | DM Sans Variable | `font-sans` (default) |
| Code, terminal, monospace | DM Mono | `font-mono` |

### Scale
Standard Tailwind type scale. No custom sizes or tracking. Use Tailwind utilities (`text-sm`, `text-base`, `text-lg`, `font-medium`, etc.) as normal.

## 4. Component Stylings

### Buttons
| Class | Use for |
|-------|---------|
| `.btn-brand` | Primary CTAs — brand-colored bg (`--btn-brand-bg`, the same in both themes), white text, 10px radius |
| `.btn-brand-muted` | Secondary brand actions — dimmed brand bg, white text |
| `.btn-brand-toggle` | Toggle buttons — 50% brand bg, primary text |

Hover/disabled states are built into the classes. For non-brand buttons, use shadcn/ui `<Button>` variants.

### Selects and switches
- A native `<select>` gets its arrow, and the room for it, from the theme (`components.css`). Don't add your own arrow or right padding. `appearance-none` opts out, and then you must draw an arrow yourself.
- An on/off setting uses `ConfigToggle`. The off track stays clearly visible against the panel, never the panel's own fill.

### Object actions (drawer and page action rows)
An integration's actions on one object follow the regular resource actions, in the drawer and on the page (where they sit at the end of the tab bar, see [Detail page headers](#detail-page-headers)):
- `objectActionClass('write')` (filled `btn-brand`) for an action that changes something; `objectActionClass('open')` (`btn-brand-muted`) for one that opens or shows something. Always an icon and a label — no icon-only object actions.
- At most about three buttons in a row; the rest go in a `RowActionMenu` with `variant="toolbar"` (vertical dots, an anchored dropdown — never a dialog behind a caret). Give each item a one-line `description` in plain words; name the operator's own term second (`Switch primary (switchover)…`).
- A disabled action stays in place, dimmed, with the reason in its tooltip (in a described menu item, in place of the description). Never write a reason into the action row: it reflows the row.
- Don't repeat the header's expand as an "Open …" button.

### Badges
Use the `<Badge>` component from `@skyhook-io/k8s-ui` — **never hand-write badge
color strings** (`bg-<color>-NN/NN text-<color>-NN …`). Those bypass the theme
(they're dark-tuned and wash out in light mode) and, worse, *overload hues across
intents* — a green `bg-green-500/20` "HTTPS" chip becomes indistinguishable from a
green "success" chip, so retuning "success" silently recolors every HTTPS tag.

**Pick the prop by what the badge MEANS, not by the color you want** (tokens are
named by intent so a future retune moves exactly the right ones):

| The badge represents… | Use | Example |
|---|---|---|
| a status / outcome | `severity=` (`success`/`warning`/`alert`/`error`/`info`/`neutral`) | `<Badge severity="error">Failed</Badge>` |
| resource health | `severity=` via `mapHealthToTone` / `getHealthBadgeColor` | health tone |
| a K8s/CRD **resource kind** | `kind=` | `<Badge kind="Middleware">Middleware</Badge>` |
| a transport **protocol/scheme** | `protocol=` (http/https/tls/tcp/udp/grpc/h2) | `<Badge protocol="HTTPS">HTTPS</Badge>` |
| a neutral **attention/FYI** marker (cross-namespace, wildcard, default, immutable) | `tone="note"` | `<Badge tone="note">cross-namespace</Badge>` |
| **local** categorical distinction (rw/ro, spot/on-demand, control-plane/worker) — hue has no global meaning, just "tell siblings apart" | `tone="accent1"`/`"accent2"`/`"accent3"` | `<Badge tone="accent1">rw</Badge>` |
| a **structural** data fragment (port, path, host, weight, name, count) | `tone="structural"` | `<Badge tone="structural" size="sm">:8080</Badge>` |
| words an **AI agent** attached to a Radar fact (evidence role chips: Cause, Symptom, Rules out) — muted accent, never a severity hue, so agent framing can't pass for a Radar finding | `tone="agent"` | `<Badge tone="agent" size="sm">Cause</Badge>` |
| genuinely one-off (last resort) | `colorClass=` | `<Badge colorClass="…">Custom</Badge>` |

```tsx
<Badge severity="success">Running</Badge>
<Badge kind="Pod">my-pod</Badge>
<Badge protocol="TCP">TCP</Badge>      {/* protocol ≠ severity: TCP is indigo, not orange/success */}
<Badge tone="note">wildcard</Badge>
<Badge tone="structural" size="sm">:443</Badge>
```

If you reach for `colorClass`, first ask whether you're inventing an intent that
should be a named token here instead — if two places want "the same accent",
that's a token, not two literals. A ratchet test
(`badge-no-handrolled.test.tsx`) fails CI if a renderer **adds** a hand-rolled
chip; the existing baseline shrinks over time, never grows.

For programmatic color lookup (e.g., dynamic table cells):
- `getKindColorClass(kind)` — returns Tailwind classes for a K8s resource kind
- `getSeverityBadge(severity)` — returns classes for a severity level
- `getResourceStatusColor(status)` — maps K8s status strings ("Running", "Pending", "Failed") to badge classes
- `getHealthBadgeColor(health)` — maps health states to badge classes
- `getHelmStatusColor(status)` — maps Helm release statuses to badge classes

All from `@skyhook-io/k8s-ui/utils/badge-colors`.

### Status Badges in Tables
Use CSS classes from `components.css` for status cells in table rows:
- `.status-healthy` — emerald
- `.status-degraded` — amber
- `.status-unhealthy` — red
- `.status-neutral` — sky
- `.status-unknown` — gray (uses theme variables)
- `.status-violet`, `.status-purple`, `.status-orange`, `.status-cyan` — special cases

### Resource Table Column Widths
Resource tables size their columns from the data (rules in `packages/k8s-ui/src/components/resources/column-sizing.ts`):
- Cells and column headers are `px-3.5 py-2.5`, the toolbar row above the table `px-4 py-2.5` with a `py-1.5` search input. These come from `TABLE_DENSITY` in `packages/k8s-ui/src/components/ui/table-density.ts`, shared by the sortable header (`TH_CLASS`), the Applications and GitOps toolbars and the GitOps insight rows, repeated in web/ for Helm releases and the Upgrade readiness and Rightsizing rows (radar-app supports older k8s-ui releases), and read by the Resources table's column-width measuring (`CELL_PADDING_PX`, the header padding): change density there, never in a cell's class list, and update the web/ copies with it (`HELM_CELL` in `HelmView.tsx`, the row classes in `UpgradeReadinessView.tsx` and `RightsizingScanView.tsx`).
- Most columns keep their curated width (the `w-*` on the column, never narrower than its header).
- Name fits its longest name, 200–480px and at most half the table's width. It is the last column to give way when the table is short, and only down to the width three quarters of its names need, and never holds more than 320px: only names wider than that are cut, and only when the alternative is scrolling sideways. When the table is still short, Name goes on to the width half its names need, but only when that ends the scrolling altogether; a table that would need more than that scrolls instead, with the columns where the first rules left them, since a Name column that cuts most names no longer does its job. Below 1920px no other column goes under its content to avoid scrolling: a usage bar without its limit or an Event without its message is worse than scrolling. Events' Name gets no such protection — the Object column already names the object — and gives way first.
- Namespace and Node fit the 95th percentile of their values, so one outlier doesn't set the width.
- Short values that are useless cut — status badges, enums, the name of a referenced object — are marked `sizing: 'fit'` on the column and fit their longest value (up to 400px, and at least the curated width) while there is room; when the table is short they give way to the curated width, or below it to what their heading and longest value need when that is less. Each needs a reader of what its cell shows, badge padding included, in `column-content-width.ts`.
- Long free text (Event messages, selectors, image lists, URLs, uncurated CRD printer columns) is marked `sizing: 'grow'` on the column. Grow columns and the fit columns' longer values share the room left over by weight, each up to its longest value.
- Room beyond that is spread over every column in proportion to its width, so the table fills the screen and keeps its proportions.
- When the table is short of room, grow columns are already at their floor; then Node shrinks toward its header (its values cut, with the full value on hover); then curated columns shrink toward their content (never below their header) where Radar knows what their cells show — the CPU and Memory bars down to their "used / limit" label; then Namespace toward its header, and the short-value fit columns no further than their curated width (or their longest value, if narrower), so they cut no more than before; then Name toward the 75th percentile of its names (at most 320px); then the table scrolls. From a 1920px-wide window up (a maximized 1080p screen with Radar's default sidebars) the table never scrolls sideways: past those bounds every column gives way, in the same order, to its heading and Name to 200px. A column that can never offer a filter (Containers, CPU, Memory, GPU, Restarts…) reserves no room for the filter button in its header.
- A few low-priority columns per kind (`dropOrder` on the column: Pods' Node; Nodes' Roles, Taints, Version and Pods; Deployments' Up-to-date; DaemonSets' Up-to-date and Available; Services' External; Ingresses' Address; PVCs' Volume; Velero Backups' Duration; InferenceServices' Mode) are left out while the table is short of room — kubectl's `-o wide` in reverse. Which ones go is decided by the room the table still lacks once every column has given back what it can without a value being cut (Name down to the width three quarters of its names need); the give-way order above then runs on the columns that remain. They come back when there is room, stay in the column picker marked "Hidden to fit" (the Columns button shows how many), and a column the user turns on, pins, sorts or filters by is never left out. Uncurated printer columns never drop: kubectl already hid their `-o wide` tier.
- Namespace is left out while the namespace picker narrows the list to one namespace; GPU shows while a listed Pod or Node requests GPUs. Neither changes the user's saved column choice.
- While the data set stays the same, measured content only widens and shared room stays with the column that had it, so columns rarely move as rows stream in (a column can still give room back when a fit column's 95th percentile grows). A width the user drags is saved and kept (from settings saved by older versions, which saved every column's width on the first drag, only Name's width is kept); "Reset widths" in the column picker undoes it.
- A cut cell ends in "…" and shows its full text on hover. Use `<TruncatedText>` for a text cell, not `<Tooltip>` around a `truncate` span, which shows a tooltip even when nothing is cut.

### Cards & Containers
| Class | Use for |
|-------|---------|
| `.card-inner` | Nested containers in drawers/renderers — base bg, subtle border, 6px radius, 8px padding |
| `.card-inner-lg` | Larger nested containers — 10px radius, 12px padding |
| `.dialog` | Modal/dialog containers — surface bg, default border, 14px radius, large shadow |

### Subtle Borders
| Class | Use for |
|-------|---------|
| `.table-divide-subtle` | Ultra-subtle dividers between table rows (apply to parent) |
| `.border-b-subtle` | Bottom border on individual elements |
| `.border-r-subtle` | Right border |
| `.border-t-subtle` | Top border |

### Unknown, partial and denied values

Keep unavailable values visible and name why they could not be read; never substitute zero, “none” or a healthy tone. Partial totals are bounds (`CertaintyGlyph`), not exact counts. Recorded declarations and observed state need distinct source labels. Use `FactValue` with `FactSource` for values and their provenance, and `worseTone` when combining health readings so an unread part cannot produce a healthy result. Workspace problem presentation maps issue severity to the canonical health tones; it does not classify evidence or authorize reads.

**Honesty is not verbosity.** Keeping provenance honest does *not* mean printing a multi-sentence epistemic proof inline under every card or inside every tooltip. Name the uncertainty concisely (`"Estimated"`, `"Partial"`, `"Permissions needed"`) and tuck source/methodology details behind `<Disclosure>` or an `(i)` tooltip.

### Operator Copy and Progressive Disclosure

**Prefer good UI/UX/design over "technically correct but less usable."** Operators scan Radar during incidents — walls of reviewer-defensive caveats, raw Kubernetes plumbing, and upstream version changelogs bury the signal and make the screen harder to act on.

**Accuracy and safety floor:** Shorter copy may omit secondary detail, but must never become false in the remaining cases. Irreversible or data-loss outcomes (drain, delete, rollback, finalizer removal) stay visible however rare. Never dismiss a finding that copy is factually wrong; rewrite it clearly and accurately.

**Clarity and UX per surface — not word counts:** Do not enforce arbitrary word or sentence limits. Optimize each surface for how an operator actually reads it:
- **Always-visible primary surfaces** (banners, dialogs, issue rows, property cells) should stay scannable so an operator immediately sees *what happened* and *what to do next*.
- **On-demand surfaces** (hover tooltips, `(i)` info tooltips, collapsed `<Disclosure>` sections) hold secondary caveats, methodology notes, upstream version quirks (`before 2.11`, `2.18/2.19`), and raw API field paths. Because hover tooltips are already hidden until requested, keep genuinely useful operational gotchas in them instead of shaving them down to hit a length target.

**Surface guidance:**
| Surface | Good UX | Anti-pattern to avoid |
|---|---|---|
| Table-header / control tooltip | Clearly state what the value means plus any non-obvious operational gotcha | Multi-sentence release notes, `"X does not establish / prove / guarantee Y"` legalisms, or deleting useful gotchas just to shorten the string |
| `(i)` info tooltip vs `<Disclosure>` | Use `(i)` for concise on-demand context; use `<Disclosure>` for multi-part explanations, command snippets, or deeper caveats | Multi-paragraph essays crammed into a hover tooltip |
| Property cell / badge | Scannable value or status label | Multi-sentence paragraphs inside a key-value cell; contradictory pairs like `Missing` + `Found by Radar` |
| `<AlertBanner>` / issue row | Scannable summary of the problem and next step; tuck methodology details into `<Disclosure>` | Nesting an `AlertBanner` inside an `AlertBanner`; stacking >2 full-width banners above content (consolidate secondary coverage notes into one strip) |
| Confirmation modal warning | Focused risk block keeping all destructive/data-loss risks visible | Stacking multiple amber alert boxes that crowd the modal, or printing upstream version matrices inline |

**Write for humans, not code reviewers or MCP agents:**
| Avoid in browser UI | Write instead |
|---|---|
| `"does not establish / prove / confirm / guarantee"` | State what it *does* show concisely (`"Estimated from current pods"`), details on hover/disclosure |
| Radar-internal PascalCase/snake_case codes (`AutoSyncBlockedEmpty`, `lower_bound`) | Human-readable labels (`"Auto-sync blocked"`, `"At least"`); keep standard Kubernetes-native reasons, kinds, and conditions (`CrashLoopBackOff`, `ImagePullBackOff`, `OOMKilled`) as-is |
| Client-go & Radar internals (`informer scope`, `authoritative cache`, `observedGeneration`, `RBAC ceiling`, `event store's ring`) | Plain operator words (`"outside Radar's namespace access"`, `"status may be out of date"`, `"permissions needed"`) |
| MCP / raw API leaks (`manage_workload restart`, `dry_run=false`, `POST /api/...`, `"the caller"`) | UI-appropriate instructions (split UI copy from MCP tool guidance when they diverge) |
| Upstream version matrices (`KEDA 2.18/2.19`, `Velero 1.16–1.18.4`, `Argo < 2.12`) in primary prose | State the practical risk clearly; put version-specific details in a collapsed `<Disclosure>` unless Radar detected the affected version |

### Times and Ages
Every relative time uses the shared tiers — seconds, minutes, hours, days (`45s`, `12m`, `4h`, `212d`) — never months or years, matching kubectl. What the text says depends on what the reader is asking:

| The value answers | Shows | Use |
|-------------------|-------|-----|
| When did it happen? ("Started", "Last Reconciled", "Last Seen", "Created") | `5m ago`, `just now` | `<TimeValue>` for a drawer property (adds the exact local time on hover); `formatRelativeAgeTime` in lists and sentences |
| How long has it existed or lasted? ("Age", "5m old", "Terminating for") | `5m` | `formatAge` / `formatCompactAge` |

A bare `5m` under "Started" or "Finished" reads as a duration, so a moment in a drawer, list or sentence always says "ago".

Table columns are a judgment call per screen, because the header already names the event. Choose what reads clearest there. Columns that mirror `kubectl get` (Age, Last Seen, Last Schedule) stay bare, as kubectl prints them. Radar's own views don't have to look like CLI output: the GitOps fleet's Last Sync and the Leases list's Last Renewed say "ago" because it reads more naturally. Keep sibling columns on one screen consistent with each other.

Go text uses `pkg/timeutil.FormatAgeShort`, with the same tiers.

## 5. Layout Principles

### Detail page headers

A workspace page (`WorkloadView` with `workspaceHeader`) has two header rows
above the tabs:
1. The location (breadcrumb) and the object's name. The page controls sit at the
   right: Investigate, copy link, refresh and collapse to drawer.
2. What the object is: its status, namespace and other essential context.

The object's own actions (Connect, Back up now, Pause…) sit at the end of the tab
bar with compare and delete, as on a regular full view, never mixed into the page
controls. When the tabs and actions don't fit on one line, the tabs drop their
icons first, then the actions wrap to a line of their own. Keep critical warnings
visible below the header.

Investigate is the same on every detail page: labelled when the object has a
problem, an icon otherwise. It reads the same status as the header's badge, so an
integration that replaces the badge with its own reading (`renderStatusBadge`)
also gives Investigate that reading, through its resource host's `diagnoseAction`. Use a disclosure for optional metadata and complete diagnostics.

### Spacing
Standard Tailwind spacing scale. No custom base unit.

### Border Radius (rounder than Tailwind defaults)
| Tailwind | Value | Use for |
|----------|-------|---------|
| `rounded` | 6px | Badges, inline elements |
| `rounded-md` | 8px | Inputs, small containers |
| `rounded-lg` | 10px | Buttons, dropdowns |
| `rounded-xl` | 14px | Cards, modals, dialogs |

### Breakpoints
| Name | Width |
|------|-------|
| `sm` | 900px |
| `md` | 1100px |
| `lg` | 1280px |
| `xl` | 1536px |

Wider than Tailwind defaults — Radar is a desktop-first tool.

## 6. Depth & Elevation

| Level | Treatment | Use for |
|-------|-----------|---------|
| Base | `bg-theme-base`, no shadow | Page background |
| Surface | `bg-theme-surface`, optional `shadow-theme-sm` | Panels, sidebars, cards |
| Fill | `bg-theme-elevated` | Inputs, chips, badges inside a panel |
| Raised | `bg-theme-raised`, `shadow-theme-md` | Dropdowns, popovers |
| Floating | `bg-theme-raised`, `shadow-theme-lg` | Modals, command palette |
| Floating bar | `bg-theme-floating`, `shadow-floating`, `rounded-full` | Selection bar over a table |
| Drawer | `bg-theme-sheet`, `shadow-drawer` | Slide-out resource drawers |
| Inner card | `.card-inner` / `.card-inner-lg` (`bg-theme-well`) | A card inside a panel or drawer |

Dark mode adds heavier shadows with subtle white inset borders for edge definition.

## 7. Motion

One curve, a handful of durations, and a primitive per surface. All timing lives in `packages/k8s-ui/src/utils/animation.ts`; radar-hub-web re-exports it so Radar and Radar Cloud move alike. Never write a duration or curve inline.

| Surface | Primitive | Timing |
|---------|-----------|--------|
| In-flow disclosure (section, row expander, "show details") | `<Collapse open>` + `<CollapseChevron open>` + `useDisclosure(open)` | `DURATION_DISCLOSURE` 300ms, symmetric, height-only (`grid-template-rows` 0fr↔1fr) |
| Menu / popover / listbox | `SelectMenu` or `RowActionMenu` where they fit, else `<PopoverSurface open origin>` around your own content. Render it always; `{open && …}` has no exit, and `web/scripts/check-motion.mjs` rejects it | 140ms in / 100ms out, from the anchor corner (`origin="top-left"` etc.) |
| Tooltip | `<Tooltip>` | Fades on the menu clock, 140ms in / 100ms out, when the pointer or focus moves on. A press, Escape or navigation hides it at once, so it never sits over what the press opened |
| Dialog / command palette | `DialogPortal`, or the same recipe with `'dialog'`. Keep it mounted and pass `open`; if it is rendered only while needed, wrap it in `<DialogPresence>` so it can still fade out. Content that loads on first use goes inside the dialog, which keeps its full size while it waits. `SearchOverlay` is the search box over a graph's pane | 220ms in / 160ms out |
| Bottom sheet | recipe with `'sheet'` | 280ms in / 220ms out |
| Side drawer | `TRANSITION_DRAWER`; backdrop uses `'drawer'` | 300ms both ways |
| Docked side panel that pushes the page (AI investigations) | `TRANSITION_SIDE_PANEL` on the panel, `sidePanelInsetTransition(property)` on everything that makes room for it | 300ms both ways, slide only. Both edges run one clock, so neither a gap nor an overlap opens between them. The page waits for a lazily loaded panel to mount, and follows the pointer with no transition while the edge is dragged |
| Hover-revealed row action (row content that swaps for an action on hover / keyboard focus) | `HOVER_REVEAL_REST` on what it replaces, `HOVER_REVEAL_ACTION` on the overlay that brings the action in, `HOVER_REVEAL_HIT` on the control inside it, all in one `group` | `DURATION_HOVER_REVEAL_IN` 200ms after `HOVER_INTENT_DELAY` 60ms / `DURATION_HOVER_REVEAL_OUT` 120ms with no delay, 3px of travel. Slower than the menu clock to match Radar's 150–200ms hover effects; the delay stops actions rippling in as the pointer sweeps a long list. Only the control takes clicks, and only while shown |
| Card that opens a page (Home cards) | `CARD_HOVER_LIFT` on the card with a hover border in its own tone, `CARD_HOVER_CHEVRON` on its chevron, in one `group`. A card whose body has its own links puts the `group` on its header and doesn't rise | 200ms on the UI curve: rises 2px onto `shadow-theme-lg`, settles back while pressed (100ms); the chevron slides 4px and takes the accent |
| Bar whose fill follows a value (usage, progress, shares) | `TRANSITION_BAR` on the fill | 300ms on the UI curve |
| Sidebar collapse / expand | `useRailSlide` | 300ms. The page takes its final size at once and slides over the sidebar; animating the width would lay the page out every frame. Header parts not held at the left edge carry `data-rail-slide="right"` or `"center"`; docked panels and corner cards are found on their own |
| Dock height, drawer↔fullscreen morph | `dockTransition`, `DURATION_DRAWER_MORPH`; whatever ends where the dock begins uses `useDockInsetTransition(property)` | Deliberately their own clocks — direct manipulation, not a reveal. The page makes room for the dock only once its code has loaded |

The curve everywhere is `CSS_EASE` = `cubic-bezier(0.32, 0.72, 0, 1)` (fast out of the gate, gentle settle: the click reads as the cause of the motion and content is legible early).

**Disclosure rules**
- Height only. No opacity fade on the panel, no overflow release at the end; the caret rotates on the same clock as the panel so an interrupted toggle reverses cleanly.
- Pick the mount policy per site, it is not cosmetic: default keeps content mounted and `inert` while closed (cheap static content); `mountLazily` for many instances with heavy collapsed content; `unmountOnExit` for subtrees that poll, subscribe, hold an editor, or must reset on close.
- One predicate drives the header's `aria-expanded`, the caret and the panel's `open`. If the panel can't open (no content yet), the header must not announce expanded.
- Rows mapped inline can't call `useDisclosure`; build ids with `disclosurePanelId(useId(), key)` so display keys with spaces don't split `aria-controls`.
- Caret convention: in-flow disclosures use `CollapseChevron` (ChevronRight → 90°). Menu triggers keep a `ChevronDown` flip toward the menu. Inside a tinted header (amber warning, red error) pass `inheritColor`.
- No native `<details>` (`web/scripts/check-motion.mjs` rejects it); `Disclosure` in k8s-ui (`packages/k8s-ui/src/components/ui/Disclosure.tsx`) is the drop-in.

**Presence rules (menus, dialogs, sheets)**
- Logical close → visual exit → disposal. Render on `shouldRender`, drive classes from `isOpen`, key dismiss / focus / keyboard logic on the logical `open`.
- While exiting: `inert` + `pointer-events-none`. Keep the last placement through the exit (don't clear an anchor at logical close). Effects that need the menu in the DOM depend on `shouldRender`, not just `open`.
- `TRANSITION_BACKDROP` / `TRANSITION_PANEL` / `TRANSITION_MENU` carry no duration on purpose; every element that uses them also gets `overlayTransitionStyle(isOpen, kind)`.
- Modal: focus restore and scroll unlock happen at logical close, not after the exit.
- A lazily loaded surface whose parent owns `useAnimatedUnmount` goes through `<LazyEntrance>` inside its Suspense boundary. The hook's clock starts at the click, so without it the first open appears already open once the code arrives.

**Reduced motion** is an app-level policy in `web/src/index.css` (durations and delays → 0, every loop runs once, spinners exempt), not a per-class list. JS-coordinated motion checks `prefersReducedMotion()` and disposes at logical close. A scroll started from JS takes its behavior from `scrollBehavior()`, never a literal `'smooth'` (same check).

## 8. Do's and Don'ts

### Do
- Use `bg-theme-surface`, `text-theme-text-secondary`, `border-theme-border` etc. for all surfaces, text, and borders
- Use `<Badge severity="...">` or `<Badge kind="...">` for all badge rendering
- Use `.btn-brand` for primary action buttons
- Use `.card-inner` / `.card-inner-lg` for nested containers
- Use `.status-healthy` / `.status-degraded` / etc. for status cells in tables
- Use `shadow-theme-sm` / `shadow-theme-md` / `shadow-theme-lg` for elevation
- Use `font-sans` (DM Sans) and `font-mono` (DM Mono) — they're the defaults
- Use `<Collapse>` + `<CollapseChevron>` for anything that expands in place, and the presence recipe (`useAnimatedUnmount` + `overlayExitMs` + `overlayTransitionStyle`) for anything that floats — see §7 Motion
- Use `naturalSort` for lists of names (`web-2` before `web-10`): sort by name, then sort that result by the column, so equal rows stay in name order
- Use `light-dark()` in CSS when adding new custom properties that need theme awareness. Note: `light-dark()` doesn't work for comma-separated values (e.g., multi-layer shadows) — use a `.dark {}` override block instead, as done in `variables.css`

### Don't
- Don't use `bg-white`, `bg-gray-*`, `bg-slate-*` for backgrounds — use `bg-theme-base/surface/elevated/hover`
- Don't use `text-gray-*`, `text-slate-*` for text — use `text-theme-text-primary/secondary/tertiary`
- Don't use `border-gray-*`, `border-slate-*` for borders — use `border-theme-border/border-light/border-subtle`
- Don't use `bg-blue-*` / `text-blue-*` for brand/accent — use `bg-accent`, `text-accent`, `.btn-brand`
- Don't use `shadow-sm` / `shadow-md` / `shadow-lg` (raw Tailwind) for cards, panels, or dialogs — use `shadow-theme-sm/md/lg`. Raw Tailwind shadows are fine on tooltips and transient floating elements.
- Don't hand-write badge color strings like `bg-emerald-100 text-emerald-700 ...` — use `<Badge>` or `badge-colors.ts` helpers
- Don't use `dark:` variants for colors that have theme tokens — the theme handles light/dark automatically
- Don't use template literals to construct Tailwind class names — Tailwind can't scan dynamic strings
- Don't hand-roll a `grid-template-rows` transition, write `duration-200` / `ease-out` / a bezier inline, render a disclosure with `open && (...)` (it snaps shut), or reach for native `<details>` — see §7 Motion
- Don't dump reviewer-defensive footnotes, upstream version matrices, MCP tool names (`dry_run=false`, `manage_workload`), client-go internals (`informer`, `cache scope`), or Radar-internal PascalCase/snake_case enums into primary UI copy (keep standard Kubernetes-native reasons/kinds/conditions as-is) — prefer clear, scannable operator copy with progressive disclosure (`<Disclosure>` / `(i)` tooltip)
- Don't nest an `<AlertBanner>` inside another `<AlertBanner>` or stack >2 full-width banners above content

**Exceptions:** Raw Tailwind color scales (`red-*`, `emerald-*`, etc.) are acceptable in:
- `Badge.tsx` and `badge-colors.ts` — static color definitions that Tailwind scans
- One-off visual effects (e.g., topology node glow, chart highlights) where no semantic token applies — use `dark:` variants for these

## 9. Responsive Behavior

Desktop-first tool. Most views assume 1100px+ viewport. Key patterns:
- Topology graph fills available space
- Resource tables truncate columns at narrower widths
- Drawers overlay from the right at fixed width
- Bottom dock (terminal/logs) collapses vertically

## 10. Agent Quick Reference

### Most Common Tokens
```
Page background:     bg-theme-base
Panel/card bg:       bg-theme-surface
Input/chip bg:       bg-theme-elevated
Menu/popover:        bg-theme-raised
Drawer:              bg-theme-sheet
Inner card/code:     .card-inner or bg-theme-well
Hover state:         bg-theme-hover

Primary text:        text-theme-text-primary
Secondary text:      text-theme-text-secondary
Muted text:          text-theme-text-tertiary

Standard border:     border-theme-border
Subtle border:       border-theme-border-subtle

Brand button:        .btn-brand
Brand accent:        bg-accent / text-accent

Card container:      .card-inner / .card-inner-lg
Dialog/modal:        .dialog

Elevation:           shadow-theme-sm / shadow-theme-md / shadow-theme-lg

Disclosure:          <Collapse open> + <CollapseChevron open> + useDisclosure(open)
Menu / popover:      <PopoverSurface open origin="top-left">
Dialog:              <DialogPortal>  (or useAnimatedUnmount + overlayTransitionStyle(isOpen, 'dialog'))

Status badge:        <Badge severity="success|warning|error|info|neutral">
Kind badge:          <Badge kind="Deployment|Pod|Service|...">
Table status cell:   .status-healthy / .status-degraded / .status-unhealthy
```

### Example Component Patterns
```tsx
// Card with header
<div className="bg-theme-surface border border-theme-border rounded-xl shadow-theme-sm">
  <div className="border-b-subtle px-4 py-3">
    <h3 className="text-theme-text-primary font-medium">Title</h3>
  </div>
  <div className="p-4 text-theme-text-secondary text-sm">Content</div>
</div>

// Primary action button
<button className="btn-brand px-4 py-2 text-sm font-medium">Deploy</button>

// A Resources table cell (padding from TABLE_DENSITY.cellClass)
<td className={clsx('border-b-subtle', TABLE_DENSITY.cellClass)}>…</td>

// Status in a table cell
<span className="badge status-healthy">Running</span>

// Nested detail section
<div className="card-inner">
  <span className="text-theme-text-tertiary text-xs">Label</span>
  <span className="text-theme-text-primary text-sm">Value</span>
</div>
```
