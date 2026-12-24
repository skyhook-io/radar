// Live forward when local and RBAC allows it; otherwise (in-cluster, Cloud)
// still the copy-paste kubectl command. The button picks live vs. copy by
// deployment mode. A namespace blocked in Radar for this person gets neither,
// like Terminal.
export function showsPortForward(canPortForward: boolean, hideConnectionActions: boolean, isLocal: boolean): boolean {
  return !hideConnectionActions && (canPortForward || !isLocal)
}
