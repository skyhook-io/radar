import type { NavCustomization } from '../context/NavCustomization'

/** Host-owned URLs for the fleet-shaped views, resolved once per customization.
 *  undefined = Radar renders the view itself. A disabled Checks stays in Radar
 *  so its unavailable state renders instead of handing off to the host. */
export function resolveFleetTakeovers(nav: NavCustomization) {
  return {
    issues: nav.fleetTakeoverHref?.('issues'),
    gitops: nav.fleetTakeoverHref?.('gitops'),
    checks: nav.disabledFeatures?.includes('checks') ? undefined : nav.fleetTakeoverHref?.('checks'),
    certs: nav.fleetTakeoverHref?.('certs'),
  }
}
