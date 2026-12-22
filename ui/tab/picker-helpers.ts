export interface AnchorRect {
  x: number
  y: number
  width: number
  height: number
}

export function clampAnchoredPopover(
  anchor: AnchorRect,
  popSize: { width: number; height: number },
  viewport: { width: number; height: number },
  margin = 8
): { left: number; top: number } {
  const vw = Math.max(popSize.width + margin * 2, viewport.width)
  const vh = Math.max(popSize.height + margin * 2, viewport.height)
  const belowTop = anchor.y + anchor.height + 4
  const aboveTop = anchor.y - popSize.height - 4

  let top = belowTop
  if (belowTop + popSize.height > vh - margin && aboveTop >= margin) {
    top = aboveTop
  } else {
    top = Math.max(margin, Math.min(belowTop, vh - popSize.height - margin))
  }

  const left = Math.max(margin, Math.min(anchor.x, vw - popSize.width - margin))
  return { left: Math.round(left), top: Math.round(top) }
}

function pad2(n: number): string {
  return String(Math.max(0, Math.trunc(n))).padStart(2, "0")
}

function pad4(n: number): string {
  return String(Math.max(1, Math.trunc(n))).padStart(4, "0")
}

export function daysInMonth(year: number, month: number): number {
  return new Date(year, month, 0).getDate()
}

export function formatDateValue(year: number, month: number, day: number): string {
  const maxDay = daysInMonth(year, month)
  return `${pad4(year)}-${pad2(month)}-${pad2(Math.min(Math.max(1, day), maxDay))}`
}

export function parseDateValue(raw: string, fallback = new Date()): { year: number; month: number; day: number } {
  const m = /^(\d{4})-(\d{2})-(\d{2})/.exec(raw.trim())
  if (m) {
    const year = Number(m[1])
    const month = Math.min(12, Math.max(1, Number(m[2])))
    const day = Math.min(daysInMonth(year, month), Math.max(1, Number(m[3])))
    return { year, month, day }
  }
  return { year: fallback.getFullYear(), month: fallback.getMonth() + 1, day: fallback.getDate() }
}

export function parseTimeValue(raw: string): { hour: number; minute: number; second: number } {
  const m = /(?:T|^)(\d{2}):(\d{2})(?::(\d{2}))?/.exec(raw.trim())
  if (m) {
    return {
      hour: Math.min(23, Math.max(0, Number(m[1]))),
      minute: Math.min(59, Math.max(0, Number(m[2]))),
      second: m[3] ? Math.min(59, Math.max(0, Number(m[3]))) : 0,
    }
  }
  return { hour: 9, minute: 0, second: 0 }
}

export function formatTimeValue(hour: number, minute: number, second: number, includeSeconds: boolean): string {
  const base = `${pad2(Math.min(23, Math.max(0, hour)))}:${pad2(Math.min(59, Math.max(0, minute)))}`
  return includeSeconds ? `${base}:${pad2(Math.min(59, Math.max(0, second)))}` : base
}

export function needsSecondsForStep(stepValue?: string, currentValue?: string): boolean {
  if (currentValue && /(?:T|^)\d{2}:\d{2}:\d{2}/.test(currentValue)) return true
  if (!stepValue || stepValue === "any") return false
  const n = Number(stepValue)
  return Number.isFinite(n) && n > 0 && n % 60 !== 0
}

export function parseMonthValue(raw: string, fallback = new Date()): { year: number; month: number } {
  const m = /^(\d{4})-(\d{2})$/.exec(raw.trim())
  if (m) {
    return { year: Number(m[1]), month: Math.min(12, Math.max(1, Number(m[2]))) }
  }
  return { year: fallback.getFullYear(), month: fallback.getMonth() + 1 }
}

export function formatMonthValue(year: number, month: number): string {
  return `${pad4(year)}-${pad2(Math.min(12, Math.max(1, month)))}`
}

export function isoWeekOfDate(year: number, month: number, day: number): { isoYear: number; isoWeek: number } {
  const d = new Date(Date.UTC(year, month - 1, day))
  const dayNum = d.getUTCDay() || 7
  d.setUTCDate(d.getUTCDate() + 4 - dayNum)
  const isoYear = d.getUTCFullYear()
  const yearStart = new Date(Date.UTC(isoYear, 0, 1))
  const isoWeek = Math.ceil(((d.getTime() - yearStart.getTime()) / 86400000 + 1) / 7)
  return { isoYear, isoWeek }
}

export function formatWeekValue(isoYear: number, isoWeek: number): string {
  return `${pad4(isoYear)}-W${pad2(Math.min(53, Math.max(1, isoWeek)))}`
}

export function parseWeekValue(raw: string, fallback = new Date()): { isoYear: number; isoWeek: number } {
  const m = /^(\d{4})-W(\d{2})$/i.exec(raw.trim())
  if (m) {
    return { isoYear: Number(m[1]), isoWeek: Math.min(53, Math.max(1, Number(m[2]))) }
  }
  return isoWeekOfDate(fallback.getFullYear(), fallback.getMonth() + 1, fallback.getDate())
}

export interface CalendarCell {
  year: number
  month: number
  day: number
  inMonth: boolean
  isoDate: string
}

/** Monday-first 6×7 calendar grid for (year, 1..12 month). */
export function buildMonthGrid(year: number, month: number): CalendarCell[] {
  const firstDow = new Date(year, month - 1, 1).getDay()
  const leading = (firstDow + 6) % 7
  const cells: CalendarCell[] = []
  for (let i = 0; i < 42; i++) {
    const dt = new Date(year, month - 1, 1 - leading + i)
    const cy = dt.getFullYear()
    const cm = dt.getMonth() + 1
    const cd = dt.getDate()
    cells.push({
      year: cy,
      month: cm,
      day: cd,
      inMonth: cy === year && cm === month,
      isoDate: formatDateValue(cy, cm, cd),
    })
  }
  return cells
}

export function normalizeHexColor(raw: string): string | null {
  const s = raw.trim().toLowerCase()
  if (/^#[0-9a-f]{6}$/.test(s)) return s
  const short = /^#([0-9a-f])([0-9a-f])([0-9a-f])$/.exec(s)
  if (short) return `#${short[1]}${short[1]}${short[2]}${short[2]}${short[3]}${short[3]}`
  return null
}
