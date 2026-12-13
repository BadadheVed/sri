/** @jest-environment node */
import { readFileSync } from 'fs'
import { join } from 'path'

// jsdom cannot compute colours, so axe's colour-contrast rule is off in
// a11y.test.tsx. This checks the token pairs the UI actually draws, straight
// from app/globals.css, in both themes (WCAG 2.x relative luminance).
const css = readFileSync(join(__dirname, '..', 'app/globals.css'), 'utf8')

function tokens(pattern: RegExp): Record<string, string> {
  const block = css.match(pattern)
  if (!block) throw new Error(`no block matched ${pattern}`)
  return Object.fromEntries([...block[1].matchAll(/--([a-z0-9-]+):\s*(#[0-9a-fA-F]{6})\s*;/g)].map(([, k, v]) => [k, v]))
}

const THEMES: Record<string, Record<string, string>> = {
  dark: tokens(/:root,\s*:root\[data-theme="dark"\]\s*\{([^}]*)\}/),
  light: tokens(/:root\[data-theme="light"\]\s*\{([^}]*)\}/),
}

function luminance(hex: string): number {
  const channel = (i: number) => {
    const c = parseInt(hex.slice(1 + i * 2, 3 + i * 2), 16) / 255
    return c <= 0.03928 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
  }
  return 0.2126 * channel(0) + 0.7152 * channel(1) + 0.0722 * channel(2)
}

function ratio(a: string, b: string): number {
  const [hi, lo] = [luminance(a), luminance(b)].sort((x, y) => y - x)
  return (hi + 0.05) / (lo + 0.05)
}

// Body-size text: 4.5:1.
const TEXT_PAIRS: [string, string][] = [
  ['text', 'bg'],
  ['text', 'surface'],
  ['text', 'surface-2'],
  ['muted', 'bg'],
  ['muted', 'surface'],
  ['muted', 'surface-2'],
  ['accent', 'bg'],
  ['accent', 'surface'],
  ['accent', 'surface-2'],
  ['accent-ink', 'accent'],
  ['accent-ink', 'bad'],
  ['good', 'bg'],
  ['good', 'surface'],
  ['warn', 'bg'],
  ['warn', 'surface'],
  ['warn', 'surface-2'],
  ['bad', 'bg'],
  ['bad', 'surface'],
  ['info', 'bg'],
  ['info', 'surface'],
]

// Control borders, focus ring, status dots: 3:1.
const UI_PAIRS: [string, string][] = [
  ['line-strong', 'bg'],
  ['line-strong', 'surface'],
  ['accent', 'bg'],
  ['accent', 'surface'],
  ['good', 'surface'],
  ['warn', 'surface'],
  ['bad', 'surface'],
  ['info', 'surface'],
]

describe.each(Object.keys(THEMES))('%s theme contrast', (theme) => {
  const t = THEMES[theme]

  test('every token the pairs use is defined', () => {
    for (const [a, b] of [...TEXT_PAIRS, ...UI_PAIRS]) {
      expect(t[a]).toBeDefined()
      expect(t[b]).toBeDefined()
    }
  })

  test.each(TEXT_PAIRS)('%s on %s is at least 4.5:1', (fg, bg) => {
    expect(ratio(t[fg], t[bg])).toBeGreaterThanOrEqual(4.5)
  })

  test.each(UI_PAIRS)('%s against %s is at least 3:1', (fg, bg) => {
    expect(ratio(t[fg], t[bg])).toBeGreaterThanOrEqual(3)
  })
})
