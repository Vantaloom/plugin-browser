import * as React from "react"
import { CheckIcon, ChevronLeftIcon, ChevronRightIcon } from "lucide-react"

import { Button } from "@vantaloom/ui/components/button"
import { cn } from "@vantaloom/ui/lib/utils"

import type { BrowserPopup, BrowserPopupAnswer } from "../sessions/api"
import { useT } from "@vantaloom/plugin-sdk/shared/i18n"
import { TabHeaderButton } from "@vantaloom/plugin-sdk/shared/tab-header"

import { ColorPickerPopover, useClampedStyle } from "./color-picker-overlay"
import { NS } from "./i18n"
import {
  buildMonthGrid,
  formatDateValue,
  formatMonthValue,
  formatTimeValue,
  formatWeekValue,
  isoWeekOfDate,
  needsSecondsForStep,
  parseDateValue,
  parseMonthValue,
  parseTimeValue,
  parseWeekValue,
} from "./picker-helpers"

export { ColorPickerPopover }

/* -------------------------------------------------------------------------- */
/* <select>（单选 / 多选 / <optgroup>）                                          */
/* -------------------------------------------------------------------------- */

export function SelectList({
  popup,
  onAnswer,
}: {
  popup: Extract<BrowserPopup, { kind: "select" }>
  onAnswer: (answer: BrowserPopupAnswer) => void
}) {
  const _t = useT(NS)
  const isMultiple = Boolean(popup.multiple)
  const firstEnabled = React.useMemo(
    () => popup.options.findIndex((o) => !o.disabled && !o.isGroup),
    [popup.options]
  )
  const [highlight, setHighlight] = React.useState(popup.selectedIndex >= 0 ? popup.selectedIndex : Math.max(0, firstEnabled))
  const [selectedSet, setSelectedSet] = React.useState<Set<number>>(
    () => new Set(popup.selectedIndices ?? (popup.selectedIndex >= 0 ? [popup.selectedIndex] : []))
  )
  const popRef = React.useRef<HTMLDivElement>(null)
  const style = useClampedStyle(popup.rect, popRef, Math.max(140, popup.rect.width))

  React.useEffect(() => popRef.current?.focus({ preventScroll: true }), [])

  const stepHighlight = (delta: number) => {
    setHighlight((cur) => {
      let idx = cur
      for (let step = 0; step < popup.options.length; step++) {
        idx = Math.max(0, Math.min(popup.options.length - 1, idx + delta))
        const item = popup.options[idx]
        if (item && !item.isGroup && !item.disabled) return idx
      }
      return cur
    })
  }

  const toggleIndex = (idx: number) => {
    const opt = popup.options[idx]
    if (!opt || opt.disabled || opt.isGroup) return
    setSelectedSet((prev) => {
      const next = new Set(prev)
      if (next.has(idx)) next.delete(idx)
      else next.add(idx)
      return next
    })
  }

  const commitMultiple = () => onAnswer({ accept: true, indices: [...selectedSet].sort((a, b) => a - b) })

  return (
    <>
      <div className="absolute inset-0 z-30" onPointerDown={() => onAnswer({ accept: false })} />
      <div
        ref={popRef}
        role="listbox"
        aria-multiselectable={isMultiple || undefined}
        tabIndex={-1}
        aria-label={_t("select.options")}
        onKeyDown={(event) => {
          if (event.key === "ArrowDown") {
            event.preventDefault()
            stepHighlight(1)
          } else if (event.key === "ArrowUp") {
            event.preventDefault()
            stepHighlight(-1)
          } else if (event.key === " " && isMultiple) {
            event.preventDefault()
            toggleIndex(highlight)
          } else if (event.key === "Enter") {
            event.preventDefault()
            if (isMultiple) commitMultiple()
            else onAnswer({ accept: true, index: highlight })
          } else if (event.key === "Escape") {
            event.preventDefault()
            onAnswer({ accept: false })
          }
        }}
        className="absolute z-40 flex max-h-72 max-w-80 flex-col rounded-lg border border-border bg-popover p-1 shadow-float outline-none"
        style={style}
      >
        <div className="min-h-0 flex-1 overflow-y-auto">
          {popup.options.map((option, index) =>
            option.isGroup ? (
              <div
                key={`grp-${index}`}
                className="px-2 pt-1.5 pb-0.5 text-caption font-medium text-muted-foreground select-none"
              >
                {option.label}
              </div>
            ) : (
              <button
                key={index}
                type="button"
                role="option"
                aria-selected={isMultiple ? selectedSet.has(index) : index === popup.selectedIndex}
                disabled={option.disabled}
                onPointerEnter={() => setHighlight(index)}
                onClick={() => {
                  if (isMultiple) toggleIndex(index)
                  else onAnswer({ accept: true, index })
                }}
                className={cn(
                  "flex h-7 w-full items-center gap-2 rounded-sm px-2 text-left text-body whitespace-nowrap text-foreground outline-none disabled:opacity-40",
                  index === highlight && "bg-muted",
                  !isMultiple && index === popup.selectedIndex && "font-medium"
                )}
              >
                {isMultiple ? (
                  <span
                    className={cn(
                      "grid size-3.5 shrink-0 place-items-center rounded-xs border",
                      selectedSet.has(index)
                        ? "border-primary bg-primary text-primary-foreground"
                        : "border-border bg-background"
                    )}
                  >
                    {selectedSet.has(index) ? <CheckIcon className="size-2.5" /> : null}
                  </span>
                ) : null}
                <span className="truncate">{option.label}</span>
              </button>
            )
          )}
        </div>
        {isMultiple ? (
          <div className="mt-1 flex items-center justify-between gap-2 border-t border-border px-1.5 pt-1.5 pb-0.5">
            <span className="text-caption text-muted-foreground">
              {_t("select.multipleCount", { count: selectedSet.size })}
            </span>
            <div className="flex items-center gap-1">
              <Button size="sm" variant="ghost" className="h-6 px-2 text-caption" onClick={() => onAnswer({ accept: false })}>
                {_t("action.cancel")}
              </Button>
              <Button size="sm" className="h-6 px-2.5 text-caption" onClick={commitMultiple}>
                {_t("action.ok")}
              </Button>
            </div>
          </div>
        ) : null}
      </div>
    </>
  )
}

/* -------------------------------------------------------------------------- */
/* <input type="date | time | datetime-local | month | week">                  */
/* -------------------------------------------------------------------------- */

export function DateTimePickerPopover({
  popup,
  onAnswer,
}: {
  popup: Extract<BrowserPopup, { kind: "date-time" }>
  onAnswer: (answer: BrowserPopupAnswer) => void
}) {
  const _t = useT(NS)
  const popRef = React.useRef<HTMLDivElement>(null)
  const style = useClampedStyle(popup.rect, popRef)
  const withSeconds = needsSecondsForStep(popup.stepValue, popup.currentValue)

  const initDate = React.useMemo(() => parseDateValue(popup.currentValue), [popup.currentValue])
  const initTime = React.useMemo(() => parseTimeValue(popup.currentValue), [popup.currentValue])
  const initMonth = React.useMemo(() => parseMonthValue(popup.currentValue), [popup.currentValue])
  const initWeek = React.useMemo(() => parseWeekValue(popup.currentValue), [popup.currentValue])

  const [viewYear, setViewYear] = React.useState(popup.inputType === "month" ? initMonth.year : initDate.year)
  const [viewMonth, setViewMonth] = React.useState(initDate.month)
  const [selDate, setSelDate] = React.useState(() => formatDateValue(initDate.year, initDate.month, initDate.day))
  const [selMonth, setSelMonth] = React.useState(initMonth.month)
  const [selWeek, setSelWeek] = React.useState(initWeek)
  const [hour, setHour] = React.useState(initTime.hour)
  const [minute, setMinute] = React.useState(initTime.minute)
  const [second, setSecond] = React.useState(initTime.second)

  const weekdays = React.useMemo(() => _t("picker.weekdays").split(","), [_t])
  const cells = React.useMemo(() => buildMonthGrid(viewYear, viewMonth), [viewYear, viewMonth])

  const shiftMonth = (delta: number) => {
    const dt = new Date(viewYear, viewMonth - 1 + delta, 1)
    setViewYear(dt.getFullYear())
    setViewMonth(dt.getMonth() + 1)
  }

  const outOfBounds = (iso: string): boolean => {
    const minD = popup.minValue?.slice(0, 10)
    const maxD = popup.maxValue?.slice(0, 10)
    if (minD && /^\d{4}-\d{2}-\d{2}$/.test(minD) && iso < minD) return true
    if (maxD && /^\d{4}-\d{2}-\d{2}$/.test(maxD) && iso > maxD) return true
    return false
  }

  const commitValue = (overrideDate?: string) => {
    const d = overrideDate ?? selDate
    switch (popup.inputType) {
      case "date":
        onAnswer({ accept: true, value: d })
        return
      case "time":
        onAnswer({ accept: true, value: formatTimeValue(hour, minute, second, withSeconds) })
        return
      case "datetime-local":
        onAnswer({ accept: true, value: `${d}T${formatTimeValue(hour, minute, second, withSeconds)}` })
        return
      case "month":
        onAnswer({ accept: true, value: formatMonthValue(viewYear, selMonth) })
        return
      case "week":
        onAnswer({ accept: true, value: formatWeekValue(selWeek.isoYear, selWeek.isoWeek) })
        return
    }
  }

  const pickToday = () => {
    const now = new Date()
    const y = now.getFullYear()
    const m = now.getMonth() + 1
    const d = now.getDate()
    setViewYear(y)
    setViewMonth(m)
    const iso = formatDateValue(y, m, d)
    setSelDate(iso)
    setSelMonth(m)
    setSelWeek(isoWeekOfDate(y, m, d))
    if (popup.inputType === "date") onAnswer({ accept: true, value: iso })
  }

  const showCalendar = popup.inputType === "date" || popup.inputType === "datetime-local" || popup.inputType === "week"
  const showTime = popup.inputType === "time" || popup.inputType === "datetime-local"

  return (
    <>
      <div className="absolute inset-0 z-30" onPointerDown={() => onAnswer({ accept: false })} />
      <div
        ref={popRef}
        role="dialog"
        aria-label={_t("picker.time")}
        onKeyDown={(e) => {
          if (e.key === "Escape") {
            e.preventDefault()
            onAnswer({ accept: false })
          } else if (e.key === "Enter") {
            e.preventDefault()
            commitValue()
          }
        }}
        className="vtl-chip-in absolute z-40 w-64 rounded-xl border border-border bg-popover p-3 shadow-float outline-none"
        style={style}
      >
        {showCalendar ? (
          <div>
            <div className="mb-2 flex items-center justify-between">
              <TabHeaderButton label={_t("picker.prevMonth")} className="size-6" onClick={() => shiftMonth(-1)}>
                <ChevronLeftIcon />
              </TabHeaderButton>
              <span className="text-body font-medium text-foreground tabular-nums">
                {_t("picker.yearMonth", { year: viewYear, month: viewMonth })}
              </span>
              <TabHeaderButton label={_t("picker.nextMonth")} className="size-6" onClick={() => shiftMonth(1)}>
                <ChevronRightIcon />
              </TabHeaderButton>
            </div>
            <div className="grid grid-cols-7 gap-0.5 text-center text-caption text-muted-foreground select-none">
              {weekdays.map((wd) => (
                <span key={wd} className="py-0.5">
                  {wd}
                </span>
              ))}
            </div>
            <div className="mt-0.5 grid grid-cols-7 gap-0.5">
              {cells.map((cell) => {
                const wk = popup.inputType === "week" ? isoWeekOfDate(cell.year, cell.month, cell.day) : null
                const active =
                  popup.inputType === "week"
                    ? wk?.isoYear === selWeek.isoYear && wk?.isoWeek === selWeek.isoWeek
                    : cell.isoDate === selDate
                const disabled = outOfBounds(cell.isoDate)
                return (
                  <button
                    key={cell.isoDate}
                    type="button"
                    disabled={disabled}
                    onClick={() => {
                      if (popup.inputType === "week" && wk) {
                        setSelWeek(wk)
                        onAnswer({ accept: true, value: formatWeekValue(wk.isoYear, wk.isoWeek) })
                      } else if (popup.inputType === "date") {
                        setSelDate(cell.isoDate)
                        commitValue(cell.isoDate)
                      } else {
                        setSelDate(cell.isoDate)
                      }
                    }}
                    className={cn(
                      "grid h-7 place-items-center rounded-md text-label tabular-nums outline-none transition-colors disabled:opacity-30",
                      active
                        ? "bg-primary font-medium text-primary-foreground"
                        : cell.inMonth
                          ? "text-foreground hover:bg-muted"
                          : "text-muted-foreground/60 hover:bg-muted/60"
                    )}
                  >
                    {cell.day}
                  </button>
                )
              })}
            </div>
          </div>
        ) : null}

        {popup.inputType === "month" ? (
          <div>
            <div className="mb-2 flex items-center justify-between">
              <TabHeaderButton label={_t("picker.prevYear")} className="size-6" onClick={() => setViewYear((y) => y - 1)}>
                <ChevronLeftIcon />
              </TabHeaderButton>
              <span className="text-body font-medium text-foreground tabular-nums">{viewYear}</span>
              <TabHeaderButton label={_t("picker.nextYear")} className="size-6" onClick={() => setViewYear((y) => y + 1)}>
                <ChevronRightIcon />
              </TabHeaderButton>
            </div>
            <div className="grid grid-cols-3 gap-1">
              {Array.from({ length: 12 }, (_, idx) => idx + 1).map((m) => (
                <button
                  key={m}
                  type="button"
                  onClick={() => {
                    setSelMonth(m)
                    onAnswer({ accept: true, value: formatMonthValue(viewYear, m) })
                  }}
                  className={cn(
                    "h-8 rounded-md text-label tabular-nums outline-none transition-colors",
                    m === selMonth ? "bg-primary font-medium text-primary-foreground" : "text-foreground hover:bg-muted"
                  )}
                >
                  {_t("picker.monthItem", { month: m })}
                </button>
              ))}
            </div>
          </div>
        ) : null}

        {showTime ? (
          <div className={cn("flex items-center gap-1.5", showCalendar && "mt-2.5 border-t border-border pt-2.5")}>
            <span className="text-label text-muted-foreground">{_t("picker.time")}</span>
            <div className="ml-auto flex items-center gap-1">
              <input
                type="number"
                min={0}
                max={23}
                aria-label={_t("picker.hour")}
                value={String(hour).padStart(2, "0")}
                onChange={(e) => setHour(Math.min(23, Math.max(0, Number(e.target.value) || 0)))}
                className="h-7 w-12 rounded-md border border-border bg-background px-1.5 text-center text-body text-foreground tabular-nums outline-none focus:border-ring"
              />
              <span className="text-muted-foreground">:</span>
              <input
                type="number"
                min={0}
                max={59}
                aria-label={_t("picker.minute")}
                value={String(minute).padStart(2, "0")}
                onChange={(e) => setMinute(Math.min(59, Math.max(0, Number(e.target.value) || 0)))}
                className="h-7 w-12 rounded-md border border-border bg-background px-1.5 text-center text-body text-foreground tabular-nums outline-none focus:border-ring"
              />
              {withSeconds ? (
                <>
                  <span className="text-muted-foreground">:</span>
                  <input
                    type="number"
                    min={0}
                    max={59}
                    aria-label={_t("picker.second")}
                    value={String(second).padStart(2, "0")}
                    onChange={(e) => setSecond(Math.min(59, Math.max(0, Number(e.target.value) || 0)))}
                    className="h-7 w-12 rounded-md border border-border bg-background px-1.5 text-center text-body text-foreground tabular-nums outline-none focus:border-ring"
                  />
                </>
              ) : null}
            </div>
          </div>
        ) : null}

        <div className="mt-2.5 flex items-center justify-between border-t border-border pt-2">
          <div className="flex items-center gap-1">
            {showCalendar ? (
              <Button size="sm" variant="ghost" className="h-6 px-2 text-caption" onClick={pickToday}>
                {_t("picker.today")}
              </Button>
            ) : null}
            <Button
              size="sm"
              variant="ghost"
              className="h-6 px-2 text-caption"
              onClick={() => onAnswer({ accept: true, value: "" })}
            >
              {_t("picker.clear")}
            </Button>
          </div>
          <div className="flex items-center gap-1">
            <Button size="sm" variant="outline" className="h-6 px-2 text-caption" onClick={() => onAnswer({ accept: false })}>
              {_t("action.cancel")}
            </Button>
            <Button size="sm" className="h-6 px-2.5 text-caption" onClick={() => commitValue()}>
              {_t("action.ok")}
            </Button>
          </div>
        </div>
      </div>
    </>
  )
}
