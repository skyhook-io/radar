import { isRightsizingScanPath } from '../../utils/page-links'
import { useLocation } from 'react-router-dom'
import { RightsizingScanLink } from '../rightsizing/RightsizingScanLink'
import { useIsFeatureDisabled } from '../../context/NavCustomization'
import { NavTab, NavTabs } from '../ui/NavTabs'

export function CostViewTabs() {
  const { pathname, search } = useLocation()
  const costDisabled = useIsFeatureDisabled('cost')
  if (costDisabled) return null
  const rightsizing = isRightsizingScanPath(pathname)
  return (
    <NavTabs label="Cost views">
      <NavTab to={{ pathname: '/cost', search }} active={!rightsizing}>
        Overview
      </NavTab>
      <NavTab link={RightsizingScanLink} active={rightsizing}>
        Rightsizing
      </NavTab>
    </NavTabs>
  )
}
