export function parseSessionId(value: string): string | null {
  let input = value.trim();
  try {
    input = decodeURIComponent(input);
  } catch {
    return null;
  }
  const match =
    input.match(/[?&]session=(cs_[a-z0-9]+)/) ??
    input.match(/\/checkout\/(cs_[a-z0-9]+)/) ??
    input.match(/^(cs_[a-z0-9]+)$/);
  return match?.[1] ?? null;
}

export function formatAmount(minor: number): string {
  return `₹${(minor / 100).toFixed(2)}`;
}