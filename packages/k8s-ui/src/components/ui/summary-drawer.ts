import { createContext } from 'react'

/**
 * True inside a kind's summary shown in the resource drawer. Workspace
 * sections there take the regular drawer's section style, so a summary drawer
 * reads like any other drawer while the same components keep their page look.
 */
export const SummaryDrawerContext = createContext(false)
