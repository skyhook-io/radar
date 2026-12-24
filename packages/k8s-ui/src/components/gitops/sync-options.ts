// argoSyncOptionsForRequest is the syncOptions to send for a sync whose
// options are `syncOptions` (undefined = the Application's own). Only a Radar
// advertising `argoSyncInheritance` reads an omitted list as the
// Application's own; an older one syncs with none, so it is sent the
// Application's options as the caller last read them.
export function argoSyncOptionsForRequest(
  syncOptions: string[] | undefined,
  applicationSyncOptions: string[] | undefined,
  serverInheritsOptions: boolean,
): string[] | undefined {
  if (syncOptions !== undefined || serverInheritsOptions) return syncOptions
  return applicationSyncOptions && applicationSyncOptions.length > 0 ? applicationSyncOptions : undefined
}
