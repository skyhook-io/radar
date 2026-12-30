// @vitest-environment jsdom
import { describe, expect, it } from 'vitest'
import { renderToStaticMarkup } from 'react-dom/server'
import { NodeGpuDebugHints, gpuDebugHintState } from './NodeGpuDebugHints'

const node = (resources: Record<string, string>, labels?: Record<string, string>) => ({ metadata: { labels }, status: { capacity: { cpu: '8', memory: '32Gi', ...resources }, allocatable: { cpu: '8', ...resources } } })

describe('gpuDebugHintState', () => {
  it('shows commands on an NVIDIA GPU node', () => {
    expect(gpuDebugHintState(node({ 'nvidia.com/gpu': '1' }), true)).toBe('commands')
    expect(gpuDebugHintState(node({ 'nvidia.com/mig-1g.5gb': '7' }), true)).toBe('commands')
    expect(gpuDebugHintState(node({ 'nvidia.com/gpu.shared': '4' }), true)).toBe('commands')
    expect(gpuDebugHintState(node({ 'nvidia.com/gpumem': '81920' }), true)).toBe('commands')
  })

  it('shows commands on NVIDIA-labelled nodes that advertise no GPUs', () => {
    expect(gpuDebugHintState(node({ 'nvidia.com/gpu': '0' }, { 'nvidia.com/gpu.product': 'NVIDIA-A100-SXM4-80GB' }), true)).toBe('commands')
    expect(gpuDebugHintState(node({}, { 'nvidia.com/gpu.present': 'true' }), true)).toBe('commands')
    expect(gpuDebugHintState(node({}, { 'cloud.google.com/gke-accelerator': 'nvidia-tesla-t4' }), true)).toBe('commands')
    expect(gpuDebugHintState(node({}, { 'nvidia.com/gpu.count': '8' }), true)).toBe('commands')
  })

  it('ignores NVIDIA GPU count labels that are not positive integers', () => {
    for (const count of ['0', '0.5', '500m', '1k', '-1', '']) {
      expect(gpuDebugHintState(node({}, { 'nvidia.com/gpu.count': count }), true)).toBe('hidden')
    }
  })

  it('says debug is unavailable on a GPU node when exec is disabled', () => {
    expect(gpuDebugHintState(node({ 'nvidia.com/gpu': '1' }), false)).toBe('unavailable')
  })

  it('stays hidden on CPU, zero-GPU and non-NVIDIA nodes', () => {
    expect(gpuDebugHintState(node({}), true)).toBe('hidden')
    expect(gpuDebugHintState(node({ 'nvidia.com/gpu': '0' }), true)).toBe('hidden')
    expect(gpuDebugHintState(node({ 'amd.com/gpu': '1' }), true)).toBe('hidden')
    expect(gpuDebugHintState(undefined, false)).toBe('hidden')
    expect(gpuDebugHintState(node({}, { 'amd.com/gpu.product-name': 'AMD_Instinct_MI300X' }), true)).toBe('hidden')
    expect(gpuDebugHintState(node({}, { 'cloud.google.com/gke-tpu-accelerator': 'tpu-v5-lite-podslice' }), true)).toBe('hidden')
    expect(gpuDebugHintState(node({}, { 'nvidia.com/gpu.present': 'false' }), true)).toBe('hidden')
  })
})

describe('NodeGpuDebugHints', () => {
  it('renders the copyable commands', () => {
    const html = new DOMParser().parseFromString(renderToStaticMarkup(<NodeGpuDebugHints state="commands" defaultOpen />), 'text/html').body.textContent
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
