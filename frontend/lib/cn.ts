type ClassValue = string | false | null | undefined

// Joins class names and skips falsy values. Callers pass layout-only classes
// (margin, width) so there are never two utilities fighting over one property.
export function cn(...values: ClassValue[]): string {
  return values.filter(Boolean).join(' ')
}
