export const THEME_STORAGE_KEY = 'sage-theme'

export type ThemeChoice = 'system' | 'light' | 'dark'
export type ResolvedTheme = 'light' | 'dark'

const CHANGE_EVENT = 'sage-theme-change'
const LIGHT_QUERY = '(prefers-color-scheme: light)'

// Set only when a localStorage write fails, so the choice still holds for the
// rest of the session in browsers that block storage.
let memoryChoice: ThemeChoice | null = null

function isChoice(value: unknown): value is ThemeChoice {
  return value === 'system' || value === 'light' || value === 'dark'
}

function prefersLight(): boolean {
  return typeof window.matchMedia === 'function' && window.matchMedia(LIGHT_QUERY).matches
}

// Dark is the default whenever the OS gives no light preference.
export function resolveTheme(choice: ThemeChoice): ResolvedTheme {
  if (choice === 'system') return prefersLight() ? 'light' : 'dark'
  return choice
}

export function applyTheme(choice: ThemeChoice): void {
  document.documentElement.setAttribute('data-theme', resolveTheme(choice))
}

export function readThemeChoice(): ThemeChoice {
  // A choice that could not be saved is the newest one the person made; the
  // value still in storage is older, so it must not win.
  if (memoryChoice) return memoryChoice
  try {
    const stored = window.localStorage.getItem(THEME_STORAGE_KEY)
    if (isChoice(stored)) return stored
  } catch {
    // Storage blocked: nothing saved to read.
  }
  return 'system'
}

export function saveThemeChoice(choice: ThemeChoice): void {
  try {
    window.localStorage.setItem(THEME_STORAGE_KEY, choice)
    memoryChoice = null
  } catch {
    memoryChoice = choice
  }
  applyTheme(choice)
  window.dispatchEvent(new Event(CHANGE_EVENT))
}

// For useSyncExternalStore: same-tab saves and other-tab storage changes.
export function subscribeThemeChoice(onChange: () => void): () => void {
  // Another tab changed the saved choice (key null: storage was cleared). That
  // is newer than anything this tab kept in memory, and this tab's data-theme
  // has to follow it too, not just the radio buttons.
  const onStorage = (event: StorageEvent) => {
    if (event.key !== null && event.key !== THEME_STORAGE_KEY) return
    memoryChoice = null
    applyTheme(readThemeChoice())
    onChange()
  }
  window.addEventListener(CHANGE_EVENT, onChange)
  window.addEventListener('storage', onStorage)
  return () => {
    window.removeEventListener(CHANGE_EVENT, onChange)
    window.removeEventListener('storage', onStorage)
  }
}

// While the choice is "system", follow the OS when it flips.
export function watchSystemTheme(): () => void {
  if (typeof window.matchMedia !== 'function') return () => {}
  const query = window.matchMedia(LIGHT_QUERY)
  const onChange = () => applyTheme('system')
  query.addEventListener('change', onChange)
  return () => query.removeEventListener('change', onChange)
}

// Inline in <head> so data-theme is right before first paint. It mirrors
// readThemeChoice + resolveTheme and must stay dependency free.
export const themeInitScript = `(function(){var c="system";try{var s=localStorage.getItem(${JSON.stringify(THEME_STORAGE_KEY)});if(s==="light"||s==="dark"||s==="system")c=s}catch(e){}var t=c;if(c==="system"){t=window.matchMedia&&window.matchMedia(${JSON.stringify(LIGHT_QUERY)}).matches?"light":"dark"}document.documentElement.setAttribute("data-theme",t)})()`
