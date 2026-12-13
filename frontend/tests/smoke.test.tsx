import { render, screen } from '@testing-library/react'
import '@testing-library/jest-dom'
import Home from '../app/page'

test('renders the SAGE landing page', () => {
  render(<Home />)
  expect(
    screen.getByRole('heading', { level: 1, name: /your cluster fixes itself/i }),
  ).toBeInTheDocument()
})
