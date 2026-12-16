import { useState } from 'react'
import { Collapse, CollapseChevron, useDisclosure } from '@skyhook-io/k8s-ui/components/ui/Collapse'
import { hasNvidiaGpuNodeLabels, isGpuResourceKey } from '@skyhook-io/k8s-ui/utils/extended-resources'
import { parseQuantityToNumber } from '@skyhook-io/k8s-ui/utils/format'
import { CopyableCommand } from '../ConnectionErrorView'

// The debug Pod mounts the node's root at /host. Where nvidia-smi lives depends
// on how the driver was installed, so each location gets its own commands.
export const NVIDIA_DRIVER_LOCATIONS = [
  { label: 'Driver installed on the node', prefix: 'chroot /host nvidia-smi' },
  { label: 'NVIDIA GPU Operator driver', prefix: 'chroot /host/run/nvidia/driver nvidia-smi' },
  { label: 'GKE-installed driver', prefix: 'chroot /host /home/kubernetes/bin/nvidia/bin/nvidia-smi' },
]

export const XID_COMMAND = 'dmesg | grep -i xid'

export type GpuDebugHintState = 'hidden' | 'unavailable' | 'commands'

// The commands are NVIDIA tools, so only NVIDIA GPU keys (whole, shared, MIG,
// vGPU) or NVIDIA node labels qualify; AMD, Intel and non-GPU accelerators get
// no hints.
export function gpuDebugHintState(node: any, canExec: boolean): GpuDebugHintState {
  const resources = [
    ...Object.entries(node?.status?.capacity ?? {}),
    ...Object.entries(node?.status?.allocatable ?? {}),
  ]
  const hasNvidiaGpu = resources.some(([key, value]) =>
    key.startsWith('nvidia.com/') && isGpuResourceKey(key) && parseQuantityToNumber(String(value)) > 0) ||
    hasNvidiaGpuNodeLabels(node?.metadata?.labels)
  if (!hasNvidiaGpu) return 'hidden'
  return canExec ? 'commands' : 'unavailable'
}

export function NodeGpuDebugHints({ state, defaultOpen = false }: { state: GpuDebugHintState; defaultOpen?: boolean }) {
  const [open, setOpen] = useState(defaultOpen)
  const disclosure = useDisclosure(open)
  if (state === 'hidden') return null

  if (state === 'unavailable') {
    return (
      <div className="shrink-0 px-3 py-1.5 border-b border-theme-border bg-theme-surface text-xs text-theme-text-secondary">
        GPU debug commands are unavailable: the debug shell needs exec access, which is disabled here.
      </div>
    )
  }

  return (
    <div className="shrink-0 max-h-[50%] overflow-y-auto border-b border-theme-border bg-theme-surface">
      <button
        type="button"
        onClick={() => setOpen((value) => !value)}
        {...disclosure.buttonProps}
        className="w-full flex items-center gap-1.5 px-3 py-1.5 text-xs font-medium text-theme-text-secondary hover:text-theme-text-primary"
      >
        <CollapseChevron open={open} className="w-3.5 h-3.5" />
        NVIDIA GPU debug commands
      </button>
      <Collapse open={open} id={disclosure.panelId}>
        <div className="px-3 pb-2 text-xs text-theme-text-secondary">
          <p className="text-theme-text-tertiary">
            Use the location that matches how the driver was installed.
          </p>
          {NVIDIA_DRIVER_LOCATIONS.map(({ label, prefix }) => (
            <div key={label} className="mt-2">
              <div>{label}</div>
              <div className="grid grid-cols-1 lg:grid-cols-2 gap-x-2">
                <CopyableCommand command={prefix} />
                <CopyableCommand command={`${prefix} pmon -c 5`} />
              </div>
            </div>
          ))}
          <div className="mt-2">
            <div>GPU errors (Xid) in the kernel log</div>
            <CopyableCommand command={XID_COMMAND} />
          </div>
        </div>
      </Collapse>
    </div>
  )
}
