import { PRICING_URL } from './cloudConnectHandoff'

// The Free plan's terms and the way to the full pricing, above the Cloud
// dialog's main button. The limit is only ever the Hub's own words: a released
// binary keeps its text for years, so the built-in wording names no limit.
export function CloudFreePlanLine({ freeTier }: { freeTier?: string }) {
  const terms = freeTier?.trim().replace(/\.$/, '') || 'free to start'
  return (
    <p className="mb-4 text-[13.5px] leading-relaxed text-theme-text-secondary">
      <span className="mr-2.5">
        <b className="text-[16px] font-semibold tracking-tight text-theme-text-primary">
          {terms.charAt(0).toUpperCase() + terms.slice(1)}
        </b>
        {!/\bcard\b/i.test(terms) && ', no card required'}
      </span>{' '}
      <a
        href={PRICING_URL}
        target="_blank"
        rel="noopener noreferrer"
        className="whitespace-nowrap text-[13px] font-medium underline underline-offset-2 hover:text-theme-text-primary"
      >
        See pricing →
      </a>
    </p>
  )
}
