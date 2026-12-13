/** @jest-environment node */
import { readFileSync } from 'fs'
import { join } from 'path'

// Pins the design tokens in app/globals.css. A palette change is a design
// decision: it should show up in a failing test, not slip in with another edit.
const root = join(__dirname, '..')
const css = readFileSync(join(root, 'app/globals.css'), 'utf8')

function tokens(selectorPattern: RegExp): Record<string, string> {
  const block = css.match(selectorPattern)
  if (!block) throw new Error(`no block matched ${selectorPattern}`)
  const out: Record<string, string> = {}
  for (const [, name, value] of block[1].matchAll(/--([a-z0-9-]+):\s*(#[0-9a-fA-F]{3,8})\s*;/g)) out[name] = value.toLowerCase()
  return out
}

const DARK = {
  bg: '#101c1e',
  surface: '#172628',
  'surface-2': '#1d3033',
  line: '#2a3f40',
  'line-strong': '#6a7e7b',
  text: '#e4eeea',
  muted: '#8fa6a0',
  accent: '#7fb59a',
  'accent-ink': '#0e1a17',
  good: '#6cc49a',
  warn: '#d9a441',
  bad: '#e5675a',
  info: '#6fa3c7',
}

const LIGHT = {
  bg: '#f4f7f5',
  surface: '#ffffff',
  'surface-2': '#ecf1ee',
  line: '#d5e0da',
  'line-strong': '#788880',
  text: '#15221e',
  muted: '#55695f',
  accent: '#2f6f57',
  'accent-ink': '#ffffff',
  good: '#2f7a57',
  warn: '#926410',
  bad: '#b8402f',
  info: '#2f6e96',
}

describe('theme tokens in app/globals.css', () => {
  test('dark values are pinned', () => {
    expect(tokens(/:root,\s*:root\[data-theme="dark"\]\s*\{([^}]*)\}/)).toEqual(DARK)
  })

  test('light values are pinned', () => {
    expect(tokens(/:root\[data-theme="light"\]\s*\{([^}]*)\}/)).toEqual(LIGHT)
  })

  test('both themes define exactly the same names', () => {
    expect(Object.keys(DARK).sort()).toEqual(Object.keys(LIGHT).sort())
  })
})

describe('type and fonts', () => {
  test('the 13px caption size is a token, so it is rem and follows the browser font size', () => {
    expect(css).toMatch(/--text-meta:\s*0\.8125rem;/)
  })

  test('the mono font is not preloaded: it is only used by code-like text', () => {
    const layout = readFileSync(join(root, 'app/layout.tsx'), 'utf8')
    const mono = layout.match(/JetBrains_Mono\(\{([^}]*)\}\)/)
    expect(mono).not.toBeNull()
    expect(mono![1]).toMatch(/preload:\s*false/)
  })
})

describe('forced colours', () => {
  const block = css.match(/@media \(forced-colors: active\)\s*\{([\s\S]*?)\n\}/)

  test('has a forced-colors section', () => {
    expect(block).not.toBeNull()
  })

  test('keeps a checked checkbox and a switch distinguishable using system colours', () => {
    const rules = block![1]
    expect(rules).toMatch(/input\[type="checkbox"\]:checked[\s\S]*?background-color:\s*Highlight/)
    expect(rules).toMatch(/forced-color-adjust:\s*none/)
    expect(rules).toMatch(/\[role="switch"\][\s\S]*?::before[\s\S]*?background-color:\s*(CanvasText|HighlightText)/)
  })
})
