// Human-readable titles for Radar-internal GitOps insight reasons and
// Argo CD / Flux condition reasons. Standard Kubernetes-native reasons
// (CrashLoopBackOff, ImagePullBackOff, OOMKilled, etc.) are intentionally
// omitted so they pass through untouched.
export const ISSUE_REASON_LABELS: Record<string, string> = {
  // Radar GitOps insights
  SyncWindowBlocked: 'Sync window blocked',
  SyncWaveBlocked: 'Sync wave blocked',
  AutoSyncBlockedEmpty: 'Auto-sync blocked',
  StuckDriftLoop: 'Stuck drift loop',
  ManualDrift: 'Manual drift',
  SelfHealDisabled: 'Self-heal disabled',
  RolledBack: 'Rolled back',
  RollbackRevisionMismatch: 'Rollback revision mismatch',
  DegradedResources: 'Degraded resources',
  PossibleCause: 'Possible cause',
  OperationFailed: 'Operation failed',
  HealthDegraded: 'Health degraded',
  HealthMissing: 'Managed resources missing',
  OutOfSyncManual: 'Out of sync (manual)',
  GitOpsControllerStalled: 'GitOps controller stalled',
  GitOpsComparisonsStale: 'GitOps comparisons stale',
  ComparisonStale: 'Comparison stale',
  ReconciliationFailed: 'Reconciliation failed',
  // Argo CD conditions
  ComparisonError: 'Comparison error',
  InvalidSpecError: 'Invalid spec',
  SyncError: 'Sync error',
  DeletionError: 'Deletion error',
  UnknownError: 'Unknown error',
  SharedResourceWarning: 'Shared resource',
  OrphanedResourceWarning: 'Orphaned resources',
  RepeatedResourceWarning: 'Repeated resource',
  ExcludedResourceWarning: 'Excluded resource',
  // Flux conditions
  SourceNotReady: 'Source not ready',
  DependencyNotReady: 'Dependency not ready',
  ArtifactFailed: 'Artifact failed',
  ChartNotReady: 'Chart not ready',
  BuildFailed: 'Build failed',
  HealthCheckFailed: 'Health check failed',
  InstallFailed: 'Install failed',
  UpgradeFailed: 'Upgrade failed',
  TestFailed: 'Test failed',
  // KubeVirt statuses and conditions
  ErrorPvcNotFound: 'PVC not found',
  FailedPvcNotFound: 'PVC not found',
  ErrorUnschedulable: 'Unschedulable',
  DataVolumeError: 'DataVolume error',
  ErrorVMStateInUse: 'VM state in use',
  GuestSyncFailed: 'Guest sync failed',
  GuestFailed: 'Guest failed',
  GuestNotRunning: 'Guest not running',
  GuestStateUnknown: 'Guest state unknown',
  PausedIOError: 'Paused on a storage error',
}

export function issueReasonLabel(reason: string): string {
  return Object.hasOwn(ISSUE_REASON_LABELS, reason) ? ISSUE_REASON_LABELS[reason]! : reason
}
