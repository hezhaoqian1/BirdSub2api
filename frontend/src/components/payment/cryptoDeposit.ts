/**
 * Display helpers shared by the user and admin sides of USDT deposits.
 * Amounts arrive as decimal strings; they are only parsed for display.
 */

/** "0x1234…cdef" */
export function shortHash(value: string | null | undefined, head = 6, tail = 4): string {
  const v = (value || '').trim()
  if (v.length <= head + tail + 3) return v
  return `${v.slice(0, head)}…${v.slice(-tail)}`
}

/** Trims a decimal string to at most `digits` fraction digits without rounding up. */
export function trimDecimals(value: string | null | undefined, digits = 6): string {
  const v = (value || '').trim()
  if (!v) return '0'
  const [whole, fraction = ''] = v.split('.')
  const kept = fraction.slice(0, digits).replace(/0+$/, '')
  return kept ? `${whole}.${kept}` : whole
}

/** "1234.5" → "1,234.50" (always two fraction digits; for balance amounts). */
export function formatCredit(value: string | number | null | undefined): string {
  const n = typeof value === 'number' ? value : Number(value || 0)
  if (!Number.isFinite(n)) return '0.00'
  return n.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 2 })
}

/** Thousands separators for a token amount, keeping its own precision (up to `digits`). */
export function formatToken(value: string | null | undefined, digits = 6): string {
  const trimmed = trimDecimals(value, digits)
  const [whole, fraction] = trimmed.split('.')
  const grouped = whole.replace(/\B(?=(\d{3})+(?!\d))/g, ',')
  return fraction ? `${grouped}.${fraction}` : grouped
}

/**
 * Balance a deposit of `amount` buys at `rate`, for the on-page estimate only
 * (the server computes the real figure from exact decimals).
 */
export function estimateCredit(amount: string | number, rate: string | number): number {
  const a = Number(amount)
  const r = Number(rate)
  if (!Number.isFinite(a) || !Number.isFinite(r) || a <= 0 || r <= 0) return 0
  return Math.round(a * r * 100 + 1e-7) / 100
}

/** Share of the required confirmations reached, 0–100. */
export function confirmationPercent(confirmations: number, required: number): number {
  if (!required || required <= 0) return 0
  return Math.max(0, Math.min(100, Math.round((confirmations / required) * 100)))
}

/** "about 1 minute" bucket for a number of seconds: returns minutes, at least 1. */
export function estimatedMinutes(seconds: number): number {
  if (!Number.isFinite(seconds) || seconds <= 0) return 1
  return Math.max(1, Math.ceil(seconds / 60))
}
