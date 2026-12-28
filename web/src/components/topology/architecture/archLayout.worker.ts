/**
 * Dedicated Web Worker for Architecture ELK layouts.
 *
 * Imports elk.bundled.js directly inside this worker thread so layout runs off
 * the main thread without emitting or spawning a standalone elk-worker.min.js
 * nested worker script.
 */
import ELK from 'elkjs/lib/elk.bundled.js'
import type { ElkNode } from 'elkjs/lib/elk.bundled.js'

// Instantiate ELK synchronously before assigning self.onmessage:
// elk.bundled.js initializes elk-worker.min.js on first construction, which
// assigns self.onmessage when running in a WorkerGlobalScope. Installing our
// handler afterward ensures this module owns worker messages while ELK runs
// inside this worker via its in-process FakeWorker.
const elk = new ELK({ algorithms: ['layered'] })

self.onmessage = async (e: MessageEvent<{ requestId: number; graph: ElkNode }>) => {
  const { requestId, graph } = e.data
  try {
    const result = await elk.layout(graph)
    self.postMessage({ requestId, result })
  } catch (err) {
    self.postMessage({
      requestId,
      error: err instanceof Error ? err.message : String(err),
    })
  }
}
