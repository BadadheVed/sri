// Starts a full-page navigation (for example to the OAuth start URL, which
// answers with a redirect to another site). It is a function of its own only
// because jsdom does not let a test replace window.location, so components
// call this and tests replace this.
export function navigateTo(url: string): void {
  window.location.assign(url);
}
