'use client'

import { useSyncExternalStore } from 'react'
import { readThemeChoice, resolveTheme, subscribeThemeChoice, type ResolvedTheme } from '@/lib/theme'

// data-theme on <html> is the source of truth (the head script, the toggle and
// the OS watcher all write it). The toggle also announces itself through
// subscribeThemeChoice; an OS flip only changes the attribute, so that is
// watched too.
function subscribe(onChange: () => void): () => void {
  const stopChoice = subscribeThemeChoice(onChange)
  const observer = new MutationObserver(onChange)
  observer.observe(document.documentElement, { attributes: true, attributeFilter: ['data-theme'] })
  return () => {
    stopChoice()
    observer.disconnect()
  }
}

function getSnapshot(): ResolvedTheme {
  const attr = document.documentElement.dataset.theme
  if (attr === 'light' || attr === 'dark') return attr
  return resolveTheme(readThemeChoice())
}

// Dark is the default theme, and the server cannot know the choice.
const getServerSnapshot = (): ResolvedTheme => 'dark'

/** The theme in effect right now, for libraries that need a mode and not CSS variables. */
export function useResolvedTheme(): ResolvedTheme {
  return useSyncExternalStore(subscribe, getSnapshot, getServerSnapshot)
}
