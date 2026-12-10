// First in the tab order. Off-screen until it takes focus, then pinned to the
// corner so a keyboard user can jump past the rail to <main id="main">.
export function SkipLink() {
  return (
    <a
      href="#main"
      className={
        'sr-only focus:not-sr-only focus:fixed focus:top-3 focus:left-3 focus:z-50 ' +
        'focus:rounded-ctl focus:bg-accent focus:px-4 focus:py-2 focus:text-sm focus:font-medium focus:text-accent-ink'
      }
    >
      Skip to content
    </a>
  )
}
