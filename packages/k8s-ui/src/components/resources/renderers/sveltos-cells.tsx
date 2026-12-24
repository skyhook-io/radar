import { TruncatedText } from '../../ui/TruncatedText'
import { getSveltosColumnValue } from '../resource-utils-sveltos'

export function SveltosCell({ resource, column }: { resource: any; column: string }) {
  const value = getSveltosColumnValue(resource, column) ?? '-'
  return <TruncatedText text={value} className={value === '-' ? 'text-sm text-theme-text-tertiary' : 'text-sm text-theme-text-secondary'} />
}
