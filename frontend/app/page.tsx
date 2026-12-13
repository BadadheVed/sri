import type { Metadata } from 'next'
import Link from 'next/link'
import { SkipLink } from '@/components/shell/SkipLink'
import { ButtonLink, Logo, ThemeToggle } from '@/components/ui'
import { HealTimeline } from '@/components/landing/HealTimeline'

export const metadata: Metadata = {
  title: { absolute: 'SAGE: autonomous SRE for Kubernetes' },
  description:
    'SAGE watches Kubernetes, diagnoses failures with a read-only AI, and applies a fix only when your settings allow it.',
}

const shell = 'mx-auto w-full max-w-[70rem] px-4 sm:px-6 lg:px-8'
const sectionTitle = 'font-display text-3xl font-semibold tracking-[-0.02em] sm:text-4xl'

const STAGES = [
  {
    name: 'Observe',
    text: 'SAGE watches Kubernetes events and, where Beyla is deployed, reads service traffic from the cluster.',
  },
  {
    name: 'Correlate',
    text: 'Signals about the same Kubernetes object, such as one pod, are grouped into one incident, so a crash loop on that pod is one problem, not dozens of alerts.',
  },
  {
    name: 'Diagnose',
    text: 'A language model investigates with read-only tools and returns a recommendation. It never changes the cluster.',
  },
  {
    name: 'Approve',
    text: 'The gate checks your mode and permissions. In manual mode the fix is held and posted to Slack.',
  },
  {
    name: 'Heal',
    text: 'Restart, scale, roll back, relax probes and more (see Settings, Permissions), then SAGE checks that the cluster recovered.',
  },
  {
    name: 'Record',
    text: 'Every decision, automatic or human, is recorded and shown on the incident.',
  },
]

const LIMITS = [
  'The AI cannot change the cluster.',
  'Deleting volumes, scaling a workload to zero and deleting a node always need a person, in any mode.',
  'Only actions you enable in Settings can run.',
  'At most five automatic fixes run per workload by default.',
  'Nothing is hidden: every decision is recorded and visible on the incident page.',
]

// A server component with no client state: it renders fully, content and the
// timeline reveal included, with JavaScript off.
export default function Home() {
  return (
    <div>
      <SkipLink />
      <header className={`${shell} flex flex-wrap items-center gap-x-4 gap-y-3 py-4`}>
        <Link href="/" aria-label="SAGE home" className="mr-auto rounded-ctl">
          <Logo />
        </Link>
        <nav aria-label="On this page" className="mr-auto hidden gap-6 text-[15px] md:flex">
          <a href="#how" className="rounded-ctl text-muted hover:text-text">
            How it works
          </a>
          <a href="#safety" className="rounded-ctl text-muted hover:text-text">
            Safety
          </a>
        </nav>
        <ThemeToggle />
        {/* Below 640px the same two buttons sit right under the headline, so the
            header drops them rather than stacking a second pair above. */}
        <div className="hidden gap-3 sm:flex">
          <ButtonLink href="/sign-in" variant="secondary">
            Sign in
          </ButtonLink>
          <ButtonLink href="/sign-up" variant="primary">
            Create account
          </ButtonLink>
        </div>
      </header>

      <main id="main" tabIndex={-1} className="focus:outline-none">
        <section className={`${shell} grid gap-12 pt-10 pb-16 sm:pt-16 lg:grid-cols-[5fr_6fr] lg:gap-16 lg:pt-24 lg:pb-28`}>
          <div className="lg:pt-2">
            <h1 className="font-display text-[2.5rem] leading-[1.04] font-semibold tracking-[-0.025em] sm:text-5xl lg:text-[3.5rem]">
              Your cluster fixes itself, inside limits you set.
            </h1>
            <p className="mt-6 text-lg text-muted">
              SAGE watches Kubernetes, diagnoses failures with a read-only AI, and applies a fix only when your
              settings allow it. Every step is logged.
            </p>
            <div className="mt-8 flex flex-wrap gap-3">
              <ButtonLink href="/sign-up" variant="primary">
                Create account
              </ButtonLink>
              <ButtonLink href="/sign-in" variant="secondary">
                Sign in
              </ButtonLink>
            </div>
          </div>
          <HealTimeline animate />
        </section>

        <section id="how" aria-labelledby="how-title" className="scroll-mt-4 border-t border-line">
          <div className={`${shell} grid gap-8 py-16 lg:grid-cols-[5fr_6fr] lg:gap-16 lg:py-24`}>
            <div className="lg:sticky lg:top-8 lg:self-start">
              <h2 id="how-title" className={sectionTitle}>
                How a decision is made
              </h2>
              <p className="mt-4 text-muted">
                Six stages, in this order. The AI takes part in one of them, and only to read.
              </p>
            </div>
            <ol role="list" className="border-b border-line">
              {STAGES.map(({ name, text }, index) => (
                <li key={name} className="grid gap-1 border-t border-line py-4 sm:grid-cols-[9rem_1fr] sm:gap-x-4">
                  <div className="flex items-baseline gap-3">
                    <span aria-hidden="true" className="w-4 font-display text-muted tabular-nums">
                      {index + 1}
                    </span>
                    <h3 className="font-display text-xl font-semibold">{name}</h3>
                  </div>
                  <p className="text-muted">{text}</p>
                </li>
              ))}
            </ol>
          </div>
        </section>

        <section id="safety" aria-labelledby="safety-title" className="scroll-mt-4 border-t border-line">
          <div className={`${shell} grid gap-8 py-16 lg:grid-cols-[5fr_6fr] lg:gap-16 lg:py-24`}>
            <h2 id="safety-title" className={`${sectionTitle} lg:sticky lg:top-8 lg:self-start`}>
              What SAGE will not do
            </h2>
            <ul role="list" className="border-b border-line">
              {LIMITS.map((limit) => (
                <li key={limit} className="border-t border-line py-5 font-display text-xl leading-snug sm:text-2xl">
                  {limit}
                </li>
              ))}
            </ul>
          </div>
        </section>
      </main>

      <footer className="border-t border-line">
        <div className={`${shell} py-8`}>
          <p className="text-sm text-muted">
            SAGE: Self-healing Autonomous Guardian Engine. BE project, Pune Institute of Computer Technology,
            Department of E&amp;TCE.
          </p>
        </div>
      </footer>
    </div>
  )
}
