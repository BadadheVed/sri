// The semantic tones a Chip can take. It lives in lib/ so the pure helpers
// that pick a tone (cluster and incident status) do not import from components/.
export type ChipTone = "neutral" | "good" | "warn" | "bad" | "info";
