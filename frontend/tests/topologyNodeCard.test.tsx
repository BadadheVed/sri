import { readFileSync } from 'fs'
import { join } from 'path'
import { render, screen, within } from '@testing-library/react'
import '@testing-library/jest-dom'
import type { NodeProps } from '@xyflow/react'

jest.mock('@xyflow/react', () => ({
  Handle: ({ type }: { type: string }) => <i data-testid={`handle-${type}`} />,
  Position: { Left: 'left', Right: 'right' },
}))

import TopologyNodeCard, { type ServiceFlowNode } from '../app/(app)/topology/TopologyNodeCard'
import type { TopologyNode } from '@/lib/topology'

const make = (overrides: Partial<TopologyNode> = {}): TopologyNode => ({
  id: 'shop/cart',
  namespace: 'shop',
  name: 'cart',
  stub: false,
  ports: [
    { port: 80, protocol: 'TCP', targetPort: '8080' },
    { port: 443, protocol: 'TCP', targetPort: 'https' },
  ],
  ...overrides,
})

const renderCard = (node: TopologyNode) =>
  render(<TopologyNodeCard {...({ data: { node } } as unknown as NodeProps<ServiceFlowNode>)} />)

it('shows the name and the muted namespace', () => {
  renderCard(make())
  expect(screen.getByText('cart')).toHaveClass('font-semibold', 'font-sans')
  expect(screen.getByText('shop')).toHaveClass('text-muted')
})

it('lists ports as items of an explicitly styled list', () => {
  renderCard(make())
  const list = screen.getByRole('list', { name: 'Ports' })
  expect(list).toHaveClass('list-none')
  const items = within(list).getAllByRole('listitem')
  expect(items.map((i) => i.textContent)).toEqual(['80/TCP to 8080', '443/TCP to https'])
  expect(items[0]).toHaveClass('font-mono')
})

it('omits the ports list when there are none', () => {
  renderCard(make({ ports: [] }))
  expect(screen.queryByRole('list')).not.toBeInTheDocument()
})

it('has a handle on each side', () => {
  renderCard(make())
  expect(screen.getByTestId('handle-target')).toBeInTheDocument()
  expect(screen.getByTestId('handle-source')).toBeInTheDocument()
})

describe('stub styling', () => {
  const card = () => document.querySelector('[data-stub], .bg-surface') as HTMLElement

  it('a stub is dashed and faded and says why', () => {
    renderCard(make({ stub: true }))
    expect(card()).toHaveAttribute('data-stub', 'true')
    expect(card()).toHaveClass('border-dashed', 'opacity-60')
    expect(screen.getByText(/outside the selection/)).toBeInTheDocument()
  })

  it('a real service is solid and fully opaque', () => {
    renderCard(make())
    expect(card()).not.toHaveAttribute('data-stub')
    expect(card()).not.toHaveClass('border-dashed')
    expect(card()).not.toHaveClass('opacity-60')
    expect(card()).toHaveClass('bg-surface', 'border-line', 'text-text')
  })
})

describe('tokens only', () => {
  const files = [
    'app/(app)/topology/TopologyNodeCard.tsx',
    'app/(app)/topology/page.tsx',
    'components/topology/ConnectionChip.tsx',
    'components/topology/NamespacePanel.tsx',
    'components/topology/TopologyEmpty.tsx',
  ]
  it.each(files)('%s has no hard-coded colours', (file) => {
    const source = readFileSync(join(__dirname, '..', file), 'utf8')
    expect(source).not.toMatch(/#[0-9a-fA-F]{3,8}\b/)
    expect(source).not.toMatch(/\b(rgb|rgba|hsl|hsla|oklch)\(/)
    expect(source).not.toMatch(/style=\{\{[^}]*\b(color|background|border)\w*:\s*['"]/)
  })
})
