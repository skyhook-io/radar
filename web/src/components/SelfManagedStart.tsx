import { ArrowLeft, ArrowUpRight } from 'lucide-react'
import { CloudFreePlanLine } from './CloudFreePlanLine'
import { SELF_HOSTED_DOCS_URL, signupUrlFor } from './cloudConnectHandoff'

// What the Cloud dialog shows after "Run Radar Cloud yourself…". Running your
// own control plane starts with a Radar Cloud account, because the Hub signs
// the Self-Managed license, so this view names that as step 1 of 3 before the
// click instead of letting a sign-up page surprise someone who came to host
// it themselves. The link carries intent=self-hosting: the Hub's sign-in page
// repeats the steps and, after sign-up or sign-in, continues on its
// Self-hosting page, where the license, its terms and the install command are.
export function SelfManagedStart({
  appUrl,
  tagUrl = (url) => url,
  freeTier,
  onBack,
}: {
  appUrl: string
  // The dialog's own link tagging (which hint opened it), so this link says
  // the same as the pitch's.
  tagUrl?: (url: string) => string
  // The Hub's Free-plan terms, which cover a Self-Managed install too.
  freeTier?: string
  onBack: () => void
}) {
  const signupUrl = tagUrl(`${signupUrlFor(appUrl, 'self-managed-signup')}&intent=self-hosting`)
  const steps = [
    {
      title: 'Create your Radar Cloud account',
      body: 'Your license is issued from it. An existing account works too.',
    },
    {
      title: 'Generate your install command',
      body: 'You do this on the Self-hosting page, which also shows what your license covers.',
    },
    {
      title: 'Install the control plane, then connect each cluster',
      body: 'One Helm command installs it. Then one command per cluster to connect it.',
    },
  ]
  return (
    <>
      <div className="min-h-0 overflow-y-auto">
        <div className="px-8 pb-5">
          <h3 className="text-[20px] font-semibold leading-tight tracking-tight text-theme-text-primary mb-1.5">
            Run Radar Cloud yourself
          </h3>
          <p className="text-[13px] leading-relaxed text-theme-text-secondary mb-5">
            Run the Radar Cloud control plane in your own infrastructure: the same fleet view, alerts, history
            and team access, and your cluster data never leaves your network.
          </p>
          <ol className="space-y-3.5">
            {steps.map((step, i) => (
              <li key={step.title} className="flex gap-3">
                <span
                  className={`flex h-5 w-5 shrink-0 items-center justify-center rounded-full text-[10.5px] font-semibold ${
                    i === 0 ? 'bg-emerald-500 text-emerald-950' : 'border border-theme-border text-theme-text-tertiary'
                  }`}
                >
                  {i + 1}
                </span>
                <div className="min-w-0">
                  <p className={`text-[13px] font-medium ${i === 0 ? 'text-theme-text-primary' : 'text-theme-text-secondary'}`}>
                    {step.title}
                  </p>
                  <p className="text-[12px] leading-relaxed text-theme-text-tertiary">{step.body}</p>
                </div>
              </li>
            ))}
          </ol>
          {/* Split by stage so a first try doesn't look like a production install:
              trying it bundles Postgres and a built-in admin. */}
          <div className="mt-5 space-y-1 text-[12px] leading-relaxed text-theme-text-tertiary">
            <p>
              <b className="font-medium text-theme-text-secondary">To try it</b>, install it in one cluster and open
              it with port-forward, no public address needed. To connect more clusters, give it an address they can
              reach.
            </p>
            <p>
              <b className="font-medium text-theme-text-secondary">For production</b>, connect your own Postgres and
              your IdP to manage users.
            </p>
            <a href={SELF_HOSTED_DOCS_URL} target="_blank" rel="noopener noreferrer" className="inline-block underline underline-offset-2 hover:text-theme-text-primary">
              Read the Self-Managed guide →
            </a>
          </div>
        </div>
      </div>
      <div className="shrink-0 px-8 py-5 bg-theme-base border-t border-theme-border">
        <CloudFreePlanLine freeTier={freeTier} />
        <div className="flex flex-wrap items-center gap-x-3 gap-y-2.5">
          <button
            onClick={onBack}
            className="inline-flex items-center gap-1.5 whitespace-nowrap text-[12.5px] text-theme-text-secondary hover:text-theme-text-primary transition-colors"
          >
            <ArrowLeft className="w-3.5 h-3.5" />
            Back to Radar Cloud
          </button>
          <a
            href={signupUrl}
            target="_blank"
            rel="noopener noreferrer"
            className="ml-auto inline-flex items-center gap-1.5 whitespace-nowrap px-5 py-2 rounded-[10px] bg-emerald-500 hover:bg-emerald-400 text-emerald-950 text-[13.5px] font-bold shadow-[0_0_22px_rgba(16,185,129,0.35)] hover:shadow-[0_0_30px_rgba(16,185,129,0.5)] transition-all"
          >
            Create your Radar Cloud account
            <ArrowUpRight className="w-4 h-4" />
          </a>
        </div>
      </div>
    </>
  )
}
