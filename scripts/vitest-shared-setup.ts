import { afterAll, vi } from 'vitest'

// Files that share a worker hand state to the next one: every global in a
// non-isolated project, process.env in a VM one. Undo what a file can set through
// Vitest once its last test finishes; files that stub at load time keep their
// stubs for all their tests.
afterAll(() => {
  vi.unstubAllGlobals()
  vi.unstubAllEnvs()
  vi.useRealTimers()
})
