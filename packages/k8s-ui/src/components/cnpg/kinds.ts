// CloudNativePG workspace kind table, kept in a dependency-free leaf module
// so routing code can reference CNPG kinds without pulling the workspace model.

export const CNPG_WORKSPACE_KEYS = [
  'clusters',
  'backups',
  'scheduledBackups',
  'poolers',
  'databases',
  'publications',
  'subscriptions',
  'databaseRoles',
  'imageCatalogs',
  'clusterImageCatalogs',
  'objectStores',
  'pods',
] as const

export type CNPGWorkspaceKey = (typeof CNPG_WORKSPACE_KEYS)[number]

export const CNPG_KIND_BY_KEY: Record<CNPGWorkspaceKey, { kind: string; group: string; plural: string }> = {
  clusters: { kind: 'Cluster', group: 'postgresql.cnpg.io', plural: 'clusters' },
  backups: { kind: 'Backup', group: 'postgresql.cnpg.io', plural: 'backups' },
  scheduledBackups: { kind: 'ScheduledBackup', group: 'postgresql.cnpg.io', plural: 'scheduledbackups' },
  poolers: { kind: 'Pooler', group: 'postgresql.cnpg.io', plural: 'poolers' },
  databases: { kind: 'Database', group: 'postgresql.cnpg.io', plural: 'databases' },
  publications: { kind: 'Publication', group: 'postgresql.cnpg.io', plural: 'publications' },
  subscriptions: { kind: 'Subscription', group: 'postgresql.cnpg.io', plural: 'subscriptions' },
  databaseRoles: { kind: 'DatabaseRole', group: 'postgresql.cnpg.io', plural: 'databaseroles' },
  imageCatalogs: { kind: 'ImageCatalog', group: 'postgresql.cnpg.io', plural: 'imagecatalogs' },
  clusterImageCatalogs: { kind: 'ClusterImageCatalog', group: 'postgresql.cnpg.io', plural: 'clusterimagecatalogs' },
  objectStores: { kind: 'ObjectStore', group: 'barmancloud.cnpg.io', plural: 'objectstores' },
  pods: { kind: 'Pod', group: '', plural: 'pods' },
}

export function isCNPGWorkspaceKind(kind: string, group: string | undefined): boolean {
  return Object.values(CNPG_KIND_BY_KEY).some((k) => k.group !== '' && k.group === (group ?? '') && k.kind === kind)
}
