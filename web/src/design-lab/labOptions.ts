// The design lab's switches. Each choice becomes a data attribute on <html>
// (data-lab-<key>="<value>"), which design-lab.css reads; the first value of
// each list is today's look, which sets no attribute.

export const LAB_OPTIONS = {
  brand: [
    { value: 'blue', label: 'Blue' },
    { value: 'emerald', label: 'Emerald' },
  ],
  surfaces: [
    { value: 'current', label: 'Today' },
    { value: 'layered', label: 'Layered' },
    { value: 'cloud', label: 'Cloud inks (as today)' },
    { value: 'cloud-layered', label: 'Cloud inks, layered' },
  ],
  sheet: [
    { value: 'current', label: 'As the surfaces set it' },
    { value: 'panel', label: 'Panel colour' },
    { value: 'lighter', label: 'Slightly lighter' },
    { value: 'raised', label: 'Raised' },
  ],
  nav: [
    { value: 'current', label: 'Tint + bar' },
    { value: 'neutral', label: 'Neutral pill' },
    { value: 'soft', label: 'Soft tint' },
    { value: 'inset', label: 'Pill + inset bar' },
  ],
  num: [
    { value: 'current', label: 'As is' },
    { value: 'mono', label: 'Mono' },
    { value: 'sans', label: 'Sans' },
  ],
  glow: [
    { value: 'off', label: 'Off' },
    { value: 'on', label: 'Corner glow' },
  ],
  art: [
    { value: 'off', label: 'Off' },
    { value: 'paper', label: 'Paper' },
    { value: 'duo', label: 'Duotone' },
    { value: 'two-ink', label: 'Two-ink' },
    { value: 'mixed', label: 'Two-ink light · Paper dark' },
  ],
  homeTop: [
    { value: 'current', label: 'Today' },
    { value: 'new', label: 'Nodes + workloads' },
  ],
  homeIssues: [
    { value: 'right', label: 'Right' },
    { value: 'left', label: 'Left' },
  ],
  homeCards: [
    { value: 'current', label: 'Today' },
    { value: 'new', label: 'New cards' },
    { value: 'grouped', label: 'New cards, grouped' },
  ],
  homeOrder: [
    { value: 'posture-first', label: 'Delivery · Posture · Platform' },
    { value: 'platform-first', label: 'Delivery · Platform · Posture' },
  ],
  homeArt: [
    { value: 'on', label: 'On' },
    { value: 'off', label: 'Off' },
  ],
} as const

export type LabKey = keyof typeof LAB_OPTIONS
export type LabState = { [K in LabKey]: (typeof LAB_OPTIONS)[K][number]['value'] }

export const LAB_LABELS: Record<LabKey, string> = {
  brand: 'Brand',
  surfaces: 'Surfaces',
  sheet: 'Drawer',
  nav: 'Nav highlight',
  num: 'Figures',
  glow: 'Page glow',
  art: 'Page drawings',
  homeTop: 'Home · top section',
  homeIssues: 'Home · issues column',
  homeCards: 'Home · cards',
  homeOrder: 'Home · section order (grouped)',
  homeArt: 'Home · drawings in new cards',
}

export const DEFAULT_LAB_STATE = Object.fromEntries(
  Object.entries(LAB_OPTIONS).map(([key, options]) => [key, options[0].value]),
) as LabState

// The combination we're recommending. A first visit starts here, with the panel
// folded to its two presets so it doesn't cover Home's Issues column.
export const RECOMMENDED_LAB_STATE: LabState = {
  brand: 'emerald',
  surfaces: 'cloud-layered',
  sheet: 'current',
  nav: 'neutral',
  num: 'current',
  glow: 'off',
  art: 'mixed',
  homeTop: 'new',
  homeIssues: 'right',
  homeCards: 'grouped',
  homeOrder: 'posture-first',
  homeArt: 'on',
}

export const sameLabState = (a: LabState, b: LabState) => (Object.keys(LAB_OPTIONS) as LabKey[]).every((key) => a[key] === b[key])

const STORAGE_KEY = 'radar-design-lab'

export function loadLabState(): { collapsed: boolean; state: LabState } {
  try {
    const saved = JSON.parse(localStorage.getItem(STORAGE_KEY) ?? 'null') as { collapsed?: boolean; state?: Partial<LabState> } | null
    if (!saved?.state) return { collapsed: true, state: { ...RECOMMENDED_LAB_STATE } }
    const state = { ...DEFAULT_LAB_STATE }
    for (const key of Object.keys(LAB_OPTIONS) as LabKey[]) {
      const value = saved.state[key]
      if (LAB_OPTIONS[key].some((option) => option.value === value)) Object.assign(state, { [key]: value })
    }
    return { collapsed: !!saved.collapsed, state }
  } catch {
    return { collapsed: true, state: { ...RECOMMENDED_LAB_STATE } }
  }
}

export function saveLabState(collapsed: boolean, state: LabState) {
  localStorage.setItem(STORAGE_KEY, JSON.stringify({ collapsed, state }))
}

export function applyLabState(state: LabState) {
  const root = document.documentElement
  for (const key of Object.keys(LAB_OPTIONS) as LabKey[]) {
    if (state[key] === DEFAULT_LAB_STATE[key]) root.removeAttribute(`data-lab-${key}`)
    else root.setAttribute(`data-lab-${key}`, state[key])
  }
}
