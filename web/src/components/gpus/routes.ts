export const GPUS_PATH = '/gpus'

export type GPUsScreen = 'overview' | 'devices' | 'workloads'

export const GPUS_SCREENS: Record<GPUsScreen, { label: string; title: string; path: string }> = {
  overview: { label: 'Overview', title: 'GPUs overview', path: GPUS_PATH },
  devices: { label: 'Devices', title: 'GPU devices', path: `${GPUS_PATH}/devices` },
  workloads: { label: 'Workloads', title: 'GPU workloads', path: `${GPUS_PATH}/workloads` },
}

export interface GPUsRoute {
  screen: GPUsScreen
}

export function parseGPUsRoute(pathname: string): GPUsRoute {
  const seg = pathname.replace(/^\/+/, '').replace(/\/+$/, '').split('/')
  if (seg[0] !== 'gpus') return { screen: 'overview' }
  if (seg[1] === 'devices') return { screen: 'devices' }
  if (seg[1] === 'workloads') return { screen: 'workloads' }
  return { screen: 'overview' }
}

export function gpusDevicesPath(classId?: string, q?: string): string {
  const qs = new URLSearchParams()
  if (classId) qs.set('class', classId)
  if (q) qs.set('q', q)
  const query = qs.toString()
  return query ? `${GPUS_SCREENS.devices.path}?${query}` : GPUS_SCREENS.devices.path
}

export function gpusWorkloadsPath(classId?: string, namespace?: string): string {
  const qs = new URLSearchParams()
  if (classId) qs.set('class', classId)
  if (namespace) qs.set('namespaces', namespace)
  const query = qs.toString()
  return query ? `${GPUS_SCREENS.workloads.path}?${query}` : GPUS_SCREENS.workloads.path
}
