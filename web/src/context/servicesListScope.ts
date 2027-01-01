import { createContext } from 'react'

// The namespaces of the Services list beside an open drawer, undefined when
// another screen is. The drawer then reads the list's own pod counts.
export const ServicesListScopeContext = createContext<string[] | undefined>(undefined)
