import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { NodeGpuDebugHints, gpuDebugHintState } from './NodeGpuDebugHints'

const node = (resources: Record<string, string>) => ({ status: { capacity: { cpu: '8', memory: '32Gi', ...resources }, allocatable: { cpu: '8', ...resources } } })

describe('gpuDebugHintState', () => {
  it('shows commands on an NVIDIA GPU node', () => {
    expect(gpuDebugHintState(node({ 'nvidia.com/gpu': '1' }), true)).toBe('commands')
    expect(gpuDebugHintState(node({ 'nvidia.com/mig-1g.5gb': '7' }), true)).toBe('commands')
  })

  it('says debug is unavailable on a GPU node when exec is disabled', () => {
    expect(gpuDebugHintState(node({ 'nvidia.com/gpu': '1' }), false)).toBe('unavailable')
  })

  it('stays hidden on CPU, zero-GPU and non-NVIDIA nodes', () => {
    expect(gpuDebugHintState(node({}), true)).toBe('hidden')
    expect(gpuDebugHintState(node({ 'nvidia.com/gpu': '0' }), true)).toBe('hidden')
    expect(gpuDebugHintState(node({ 'amd.com/gpu': '1' }), true)).toBe('hidden')
    expect(gpuDebugHintState(undefined, false)).toBe('hidden')
  })
})

describe('NodeGpuDebugHints', () => {
  it('renders the copyable commands', () => {
    const html = renderToStaticMarkup(<NodeGpuDebugHints state="commands" defaultOpen />).replace(/<[^>]+>/g, '')
    expect(html).toContain('chroot /host nvidia-smi')
    expect(html).toContain('chroot /host/run/nvidia/driver nvidia-smi pmon -c 5')
    expect(html).toContain('chroot /host /home/kubernetes/bin/nvidia/bin/nvidia-smi')
    expect(html).toContain('dmesg | grep -i xid')
  })

  it('renders no commands when exec is disabled', () => {
    const html = renderToStaticMarkup(<NodeGpuDebugHints state="unavailable" />)
    expect(html).toContain('unavailable')
    expect(html).not.toContain('nvidia-smi')
  })

  it('renders nothing on CPU nodes', () => {
    expect(renderToStaticMarkup(<NodeGpuDebugHints state="hidden" />)).toBe('')
  })
})
