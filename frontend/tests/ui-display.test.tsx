import { render, screen, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import { Chip, Logo, Table, TBody, TD, TH, THead, TR } from '@/components/ui'

describe('Chip', () => {
  test('sets its text at 0.8125rem through the type token, not a pixel value', () => {
    render(<Chip>Live</Chip>)
    expect(screen.getByText('Live')).toHaveClass('text-meta')
    expect(screen.getByText('Live').className).not.toContain('13px')
  })

  test('renders its text and defaults to the neutral tone', () => {
    render(<Chip>Waiting for agent</Chip>)
    const chip = screen.getByText('Waiting for agent')
    expect(chip).toBeVisible()
    expect(chip).toHaveAttribute('data-tone', 'neutral')
  })

  test.each(['neutral', 'good', 'warn', 'bad', 'info'] as const)('supports the %s tone', (tone) => {
    render(<Chip tone={tone}>Status text</Chip>)
    expect(screen.getByText('Status text')).toHaveAttribute('data-tone', tone)
  })

  test('tones look different and the label stays real text', () => {
    render(
      <>
        <Chip tone="good">Connected</Chip>
        <Chip tone="bad">Disconnected</Chip>
      </>,
    )
    expect(screen.getByText('Connected').className).not.toBe(
      screen.getByText('Disconnected').className,
    )
  })
})

describe('Table', () => {
  function Sample({ label }: { label?: string }) {
    return (
      <Table label={label}>
        <THead>
          <TR>
            <TH>Cluster</TH>
            <TH numeric>Nodes</TH>
          </TR>
        </THead>
        <TBody>
          <TR>
            <TD>kind-sage</TD>
            <TD numeric>3</TD>
          </TR>
        </TBody>
      </Table>
    )
  }

  test('renders a semantic table with column headers', () => {
    render(<Sample />)
    expect(screen.getByRole('table')).toBeInTheDocument()
    const headers = screen.getAllByRole('columnheader')
    expect(headers.map((h) => h.textContent)).toEqual(['Cluster', 'Nodes'])
    expect(headers[0]).toHaveAttribute('scope', 'col')
    expect(screen.getByRole('cell', { name: 'kind-sage' })).toBeInTheDocument()
  })

  test('cells are left aligned unless they opt in to numeric alignment', () => {
    render(<Sample />)
    const [name, nodes] = screen.getAllByRole('columnheader')
    expect(name).not.toHaveClass('text-right')
    expect(nodes).toHaveClass('text-right')
    expect(screen.getByRole('cell', { name: 'kind-sage' })).not.toHaveClass('text-right')
    expect(screen.getByRole('cell', { name: '3' })).toHaveClass('text-right')
  })

  test('wraps the table in a horizontal scroll container', () => {
    render(<Sample />)
    const table = screen.getByRole('table')
    expect(table.parentElement).toHaveClass('overflow-x-auto')
  })

  test('a labelled table becomes a focusable named region so keyboards can scroll it', () => {
    render(<Sample label="Clusters" />)
    const region = screen.getByRole('region', { name: 'Clusters' })
    expect(region).toHaveAttribute('tabindex', '0')
    expect(within(region).getByRole('table')).toBeInTheDocument()
  })

  test('rows are separated by rules, not zebra stripes', () => {
    render(<Sample />)
    const row = screen.getAllByRole('row')[1]
    expect(row).toHaveClass('border-b')
    expect(row.className).not.toMatch(/odd:|even:/)
  })
})

describe('Logo', () => {
  test('is an image named SAGE with a decorative mark', () => {
    const { container } = render(<Logo />)
    expect(screen.getByRole('img', { name: 'SAGE' })).toBeInTheDocument()
    expect(container.querySelector('svg')).toHaveAttribute('aria-hidden', 'true')
    expect(screen.getByText('SAGE')).toBeInTheDocument()
  })

  test('accepts a className', () => {
    render(<Logo className="text-xl" />)
    expect(screen.getByRole('img', { name: 'SAGE' })).toHaveClass('text-xl')
  })
})
