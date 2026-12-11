import { useLocation } from 'react-router-dom'
import { useAPIResources } from '../../api/apiResources'
import { useCapabilities } from '../../api/client'
import { hasVulnerabilityReports } from '../../api/vulnerabilities'
import { NavTab, NavTabs } from '../ui/NavTabs'

export function ChecksViewTabs() {
  const { pathname, search } = useLocation()
  const { data: resources } = useAPIResources()
  const { data: capabilities } = useCapabilities()
  const upgrade = pathname.startsWith('/checks/upgrade')
  const vulnerabilities = pathname.startsWith('/checks/vulnerabilities')
  const current = new URLSearchParams(search)
  const browsing = new URLSearchParams()
  for (const key of ['namespace', 'namespaces']) {
    const value = current.get(key)
    if (value) browsing.set(key, value)
  }
  const upgradeSearch = new URLSearchParams(browsing)
  const target = current.get('target')
  if (target) upgradeSearch.set('target', target)

  return (
    <NavTabs label="Check views">
      <NavTab to={{ pathname: '/checks', search: browsing.toString() }} active={!upgrade && !vulnerabilities}>
        Best practices
      </NavTab>
      <NavTab to={{ pathname: '/checks/upgrade', search: upgradeSearch.toString() }} active={upgrade}>
        Upgrade impact
      </NavTab>
      {(vulnerabilities || capabilities?.features?.runtimeAdvisoryChecks || hasVulnerabilityReports(resources)) && (
        <NavTab to={{ pathname: '/checks/vulnerabilities', search: browsing.toString() }} active={vulnerabilities}>
          Vulnerabilities
        </NavTab>
      )}
    </NavTabs>
  )
}
