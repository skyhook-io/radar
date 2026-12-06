import { createContext, useContext } from 'react'
import { DEFAULT_LAB_STATE, type LabState } from './labOptions'

// Kept apart from DesignLab so the app can read the lab's choices without
// pulling in its styles: Radar Hub never mounts the lab and gets today's look.
export const LabContext = createContext<LabState>(DEFAULT_LAB_STATE)

export function useLab(): LabState {
  return useContext(LabContext)
}
