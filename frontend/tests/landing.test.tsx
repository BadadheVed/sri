import { render, screen, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import Home, { metadata } from '@/app/page'

function timelineRows() {
  const timeline = screen.getByRole('list', { name: 'Recorded self-heal timeline' })
  return within(timeline).getAllByRole('listitem')
}

describe('landing page', () => {
  test('leads with the product promise as the page heading', () => {
    render(<Home />)
    expect(
      screen.getByRole('heading', { level: 1, name: 'Your cluster fixes itself, inside limits you set.' }),
    ).toBeInTheDocument()
    expect(
      screen.getByText(
        'SAGE watches Kubernetes, diagnoses failures with a read-only AI, and applies a fix only when your settings allow it. Every step is logged.',
      ),
    ).toBeInTheDocument()
  })

  test('starts with a skip link to the main region', () => {
    render(<Home />)
    const link = screen.getByRole('link', { name: 'Skip to content' })
    expect(link).toHaveAttribute('href', '#main')
    expect(screen.getByRole('main')).toHaveAttribute('id', 'main')
    expect(screen.getByRole('main')).toHaveAttribute('tabindex', '-1')
    expect(document.body.querySelector('a, button')).toBe(link)
  })

  test('names the product in the header, a heading and the footer', () => {
    render(<Home />)
    expect(within(screen.getByRole('banner')).getByRole('img', { name: 'SAGE' })).toBeInTheDocument()
    expect(screen.getByRole('heading', { level: 2, name: /SAGE/ })).toBeInTheDocument()
    expect(screen.getByRole('contentinfo')).toHaveTextContent(
      'SAGE: Self-healing Autonomous Guardian Engine. BE project, Pune Institute of Computer Technology, Department of E&TCE.',
    )
  })

  test('titles the page with the product name and what it does', () => {
    expect(metadata.title).toEqual({ absolute: 'SAGE: autonomous SRE for Kubernetes' })
  })

  test('the old scaffold copy is gone', () => {
    render(<Home />)
    expect(screen.queryByText(/SRE Platform/i)).not.toBeInTheDocument()
  })

  describe('recorded self-heal timeline', () => {
    test('has the five recorded events at their exact times, in order', () => {
      render(<Home />)
      const rows = timelineRows()
      expect(rows).toHaveLength(5)
      expect(rows.map((row) => row.querySelector('[data-time]')?.textContent)).toEqual([
        '0.0 s',
        '13.5 s',
        '13.9 s',
        '14.0 s',
        '14.9 s',
      ])
      expect(rows[0]).toHaveTextContent('Detected: pod in failtest cannot pull its image (ImagePullError)')
      expect(rows[1]).toHaveTextContent(
        'Diagnosed: wrong image tag; recommended rollback_deployment, confidence 0.95',
      )
      expect(rows[2]).toHaveTextContent('Gate: auto mode, action permitted; executed')
      expect(rows[3]).toHaveTextContent('Verified: rollout complete, image back to nginx:1.25')
      expect(rows[4]).toHaveTextContent('Slack notified')
    })

    test('sets only the three real identifiers in monospace', () => {
      render(<Home />)
      const timeline = screen.getByRole('list', { name: 'Recorded self-heal timeline' })
      const mono = Array.from(timeline.querySelectorAll('code')).map((node) => node.textContent)
      expect(mono).toEqual(['failtest', 'rollback_deployment', 'nginx:1.25'])
    })

    test('says where and how it was recorded', () => {
      render(<Home />)
      expect(
        screen.getByText('Recorded on a 3-node kind cluster. Failure injected on purpose.'),
      ).toBeInTheDocument()
    })

    test('reveals once, row by row, and shows every row at once under reduced motion', () => {
      const { container } = render(<Home />)
      const rows = timelineRows()
      expect(rows.map((row) => row.style.getPropertyValue('--i'))).toEqual(['0', '1', '2', '3', '4'])

      const css = Array.from(container.querySelectorAll('style'))
        .map((node) => node.textContent)
        .join('\n')
      expect(css).toMatch(/animation:\s*sage-reveal 420ms ease-out both/)
      expect(css).toMatch(/animation-delay:\s*calc\(var\(--i\) \* 220ms\)/)
      // translate of 6px, as designed
      expect(css).toMatch(/translateY\(6px\)/)
      const reduced = css.match(/@media \(prefers-reduced-motion: reduce\)\s*\{([^}]*\{[^}]*\})\s*\}/)
      expect(reduced?.[1]).toMatch(/animation:\s*none/)
    })
  })

  describe('navigation', () => {
    test('sends visitors to sign in and to create an account', () => {
      render(<Home />)
      const createLinks = screen.getAllByRole('link', { name: 'Create account' })
      const signInLinks = screen.getAllByRole('link', { name: 'Sign in' })
      expect(createLinks.length).toBeGreaterThanOrEqual(2)
      expect(signInLinks.length).toBeGreaterThanOrEqual(2)
      createLinks.forEach((link) => expect(link).toHaveAttribute('href', '/sign-up'))
      signInLinks.forEach((link) => expect(link).toHaveAttribute('href', '/sign-in'))
    })

    test('the header links to the two sections on the page and has the theme toggle', () => {
      render(<Home />)
      const header = screen.getByRole('banner')
      expect(within(header).getByRole('link', { name: 'How it works' })).toHaveAttribute('href', '#how')
      expect(within(header).getByRole('link', { name: 'Safety' })).toHaveAttribute('href', '#safety')
      expect(within(header).getByRole('radiogroup', { name: 'Theme' })).toBeInTheDocument()
    })

    test('the anchors have targets', () => {
      const { container } = render(<Home />)
      expect(container.querySelector('#how')).not.toBeNull()
      expect(container.querySelector('#safety')).not.toBeNull()
    })
  })

  describe('how a decision is made', () => {
    test('is an ordered list of the six stages, in order', () => {
      render(<Home />)
      const section = document.getElementById('how') as HTMLElement
      expect(within(section).getByRole('heading', { level: 2, name: 'How a decision is made' })).toBeInTheDocument()
      const stages = within(within(section).getByRole('list')).getAllByRole('listitem')
      expect(section.querySelector('ol')).not.toBeNull()
      expect(stages.map((item) => item.querySelector('h3')?.textContent)).toEqual([
        'Observe',
        'Correlate',
        'Diagnose',
        'Approve',
        'Heal',
        'Record',
      ])
    })

    test('says what the first two stages do, no more than the backend does', () => {
      render(<Home />)
      // Traffic comes from Beyla, which not every install runs.
      expect(
        screen.getByText(
          'SAGE watches Kubernetes events and, where Beyla is deployed, reads service traffic from the cluster.',
        ),
      ).toBeInTheDocument()
      // Incidents are grouped per Kubernetes object (a pod), not per workload.
      expect(
        screen.getByText(
          'Signals about the same Kubernetes object, such as one pod, are grouped into one incident, so a crash loop on that pod is one problem, not dozens of alerts.',
        ),
      ).toBeInTheDocument()
    })

    test('does not say the audit log holds every decision (Slack approvals live in the approvals table)', () => {
      const { container } = render(<Home />)
      expect(container.textContent).not.toMatch(/audit log/i)
    })

    test('does not imply grouping or metrics at workload level', () => {
      const { container } = render(<Home />)
      expect(container.textContent).not.toMatch(/same workload/i)
      expect(container.textContent).not.toMatch(/workload metrics/i)
    })

    test('says what each late stage does, exactly', () => {
      render(<Home />)
      expect(
        screen.getByText(
          'A language model investigates with read-only tools and returns a recommendation. It never changes the cluster.',
        ),
      ).toBeInTheDocument()
      expect(
        screen.getByText(
          'The gate checks your mode and permissions. In manual mode the fix is held and posted to Slack.',
        ),
      ).toBeInTheDocument()
      expect(
        screen.getByText(
          'Restart, scale, roll back, relax probes and more (see Settings, Permissions), then SAGE checks that the cluster recovered.',
        ),
      ).toBeInTheDocument()
      expect(
        screen.getByText('Every decision, automatic or human, is recorded and shown on the incident.'),
      ).toBeInTheDocument()
    })

    test('does not claim anything the product does not do', () => {
      const { container } = render(<Home />)
      const text = container.textContent ?? ''
      expect(text).not.toMatch(/qdrant/i)
      expect(text).not.toMatch(/blast.radius/i)
      expect(text).not.toMatch(/undo|rolls? back automatically|automatic rollback/i)
      expect(text).not.toMatch(/resumes?/i)
      expect(text).not.toMatch(/multi-cluster/i)
    })
  })

  describe('what SAGE will not do', () => {
    test('lists the five limits as a plain list', () => {
      render(<Home />)
      const section = document.getElementById('safety') as HTMLElement
      expect(within(section).getByRole('heading', { level: 2, name: 'What SAGE will not do' })).toBeInTheDocument()
      const items = within(within(section).getByRole('list')).getAllByRole('listitem')
      expect(items.map((item) => item.textContent)).toEqual([
        'The AI cannot change the cluster.',
        'Deleting volumes, scaling a workload to zero and deleting a node always need a person, in any mode.',
        'Only actions you enable in Settings can run.',
        'At most five automatic fixes run per workload by default.',
        'Nothing is hidden: every decision is recorded and visible on the incident page.',
      ])
    })
  })

  test('uses plain copy: no arrows on actions, no tracked all-caps labels', () => {
    const { container } = render(<Home />)
    expect(container.textContent).not.toMatch(/[→➜➔]/)
    expect(container.innerHTML).not.toMatch(/uppercase|tracking-(wide|wider|widest)/)
  })
})
