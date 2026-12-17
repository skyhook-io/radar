// Vendor-declared table columns from a CRD's additionalPrinterColumns,
// evaluated server-side (see internal/server/printer_columns.go) and shipped
// with the list response. Wire-shape types and sanitizer live in this leaf
// module so API callers do not pull resource status evaluators.

/** One column definition, as the CRD declared it. */
export interface PrinterColumnDef {
  name: string
  /** Source provenance; absent when a supported older Radar omits it. Never evaluated by the UI. */
  jsonPath?: string
  type?: string
  format?: string
  /** The vendor's own text. Absent for most CRDs, which declare none. */
  description?: string
  /** kubectl's `-o wide` tier. Declared, but not shown by default. */
  priority?: number
}

export interface PrinterTable {
  /** The kind these columns describe, echoed by the server. */
  kind?: string
  group?: string
  columns: PrinterColumnDef[]
  /** metadata.uid -> one value per entry in `columns`, same order. */
  cells: Record<string, unknown[]>
}

/**
 * Drops anything malformed. The server owns this shape, but it crosses the
 * wire, and a bad entry would otherwise produce a dead column or crash a map.
 */
export function sanitizePrinterTable(raw: any): PrinterTable | null {
  if (!raw || !Array.isArray(raw.columns) || raw.columns.length === 0) return null
  const seen = new Set<string>()
  const columns: PrinterColumnDef[] = []
  const keptIdx: number[] = []
  raw.columns.forEach((c: any, i: number) => {
    if (!c || typeof c.name !== 'string') return
    const name = c.name.trim()
    if (!name || seen.has(name)) return
    seen.add(name)
    columns.push({
      name,
      type: typeof c.type === 'string' ? c.type : undefined,
      ...(typeof c.jsonPath === 'string' ? { jsonPath: c.jsonPath } : {}),
      format: typeof c.format === 'string' ? c.format : undefined,
      description: typeof c.description === 'string' ? c.description : undefined,
      priority: typeof c.priority === 'number' ? c.priority : 0,
    })
    keptIdx.push(i)
  })
  if (!columns.length) return null

  const cells: Record<string, unknown[]> = {}
  const rawCells = raw.cells && typeof raw.cells === 'object' ? raw.cells : {}
  for (const uid of Object.keys(rawCells)) {
    const row = rawCells[uid]
    if (!Array.isArray(row)) continue
    // Realign to the surviving columns, or a dropped duplicate would shift
    // every later value into the wrong column.
    cells[uid] = keptIdx.map(i => row[i])
  }
  return {
    kind: typeof raw.kind === 'string' ? raw.kind : undefined,
    group: typeof raw.group === 'string' ? raw.group : undefined,
    columns,
    cells,
  }
}
