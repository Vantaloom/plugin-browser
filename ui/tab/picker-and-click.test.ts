import assert from "node:assert/strict"
import test from "node:test"

import {
  buildMonthGrid,
  clampAnchoredPopover,
  formatDateValue,
  formatMonthValue,
  formatTimeValue,
  formatWeekValue,
  isoWeekOfDate,
  needsSecondsForStep,
  normalizeHexColor,
  parseDateValue,
  parseTimeValue,
} from "./picker-helpers"
import { ClickCountTracker } from "./click-tracker"

test("clampAnchoredPopover: flips popover above control when bottom overflows viewport and clamps horizontal edges", () => {
  const flipped = clampAnchoredPopover(
    { x: 520, y: 460, width: 120, height: 28 },
    { width: 240, height: 200 },
    { width: 640, height: 520 }
  )
  // Below would be 492 + 200 = 692 > 512; flipping above gives 460 - 200 - 4 = 256
  assert.equal(flipped.top, 256)
  // Horizontal clamped to 640 - 240 - 8 = 392
  assert.equal(flipped.left, 392)
})

test("picker-helpers: parses and formats HTML5 date, time, month, ISO week, and #rrggbb color values", () => {
  const d = parseDateValue("2026-12-18")
  assert.equal(formatDateValue(d.year, d.month, d.day), "2026-12-18")

  const t = parseTimeValue("2026-12-18T14:35:09")
  assert.equal(formatTimeValue(t.hour, t.minute, t.second, false), "14:35")
  assert.equal(formatTimeValue(t.hour, t.minute, t.second, true), "14:35:09")
  assert.equal(needsSecondsForStep("15", ""), true)
  assert.equal(needsSecondsForStep("60", ""), false)

  assert.equal(formatMonthValue(2026, 7), "2026-07")
  const wk = isoWeekOfDate(2026, 12, 18)
  assert.match(formatWeekValue(wk.isoYear, wk.isoWeek), /^2026-W\d{2}$/)

  const grid = buildMonthGrid(2026, 12)
  assert.equal(grid.length, 42)
  assert.ok(grid.some((c) => c.isoDate === "2026-12-18" && c.inMonth))

  assert.equal(normalizeHexColor("#3BF"), "#33bbff")
  assert.equal(normalizeHexColor("#8B5CF6"), "#8b5cf6")
  assert.equal(normalizeHexColor("not-a-color"), null)
})

test("ClickCountTracker: synthesizes double and triple clickCount within 400ms and 6px even when PointerEvent.detail is 0", () => {
  const tracker = new ClickCountTracker()
  assert.equal(tracker.recordDown(0, 100, 200, 1000), 1)
  assert.equal(tracker.recordUp(0), 1)

  assert.equal(tracker.recordDown(0, 102, 201, 1180), 2)
  assert.equal(tracker.recordUp(0), 2)

  assert.equal(tracker.recordDown(0, 101, 200, 1340), 3)
  assert.equal(tracker.recordUp(0), 3)

  // Fourth fast click wraps to 1; distant click or delayed click also starts at 1
  assert.equal(tracker.recordDown(0, 101, 200, 1480), 1)
  assert.equal(tracker.recordDown(0, 250, 200, 1550), 1)
})
