import * as React from "react"

import { Button } from "@vantaloom/ui/components/button"
import { cn } from "@vantaloom/ui/lib/utils"

import type { BrowserPopup, BrowserPopupAnswer } from "../sessions/api"
import { useT } from "@vantaloom/plugin-sdk/shared/i18n"

import { NS } from "./i18n"
import { type AnchorRect, clampAnchoredPopover, normalizeHexColor } from "./picker-helpers"

export function useClampedStyle(
  anchor: AnchorRect,
  ref: React.RefObject<HTMLDivElement | null>,
  minWidth?: number
): React.CSSProperties {
  const [pos, setPos] = React.useState<{ left: number; top: number }>({
    left: Math.max(8, Math.round(anchor.x)),
    top: Math.max(8, Math.round(anchor.y + anchor.height + 4)),
  })

  React.useLayoutEffect(() => {
    const el = ref.current
    const parent = el?.parentElement
    if (!el || !parent) return
    const measure = () => {
      setPos(
        clampAnchoredPopover(
          anchor,
          { width: el.offsetWidth || minWidth || 200, height: el.offsetHeight || 220 },
          { width: parent.clientWidth, height: parent.clientHeight }
        )
      )
    }
    measure()
    const obs = new ResizeObserver(measure)
    obs.observe(parent)
    obs.observe(el)
    return () => obs.disconnect()
  }, [anchor, minWidth, ref])

  return minWidth ? { left: pos.left, top: pos.top, minWidth } : { left: pos.left, top: pos.top }
}

const COLOR_SWATCHES = [
  "#000000", "#475569", "#94a3b8", "#ffffff",
  "#ef4444", "#f97316", "#f59e0b", "#eab308",
  "#22c55e", "#10b981", "#06b6d4", "#3b82f6",
  "#6366f1", "#8b5cf6", "#d946ef", "#ec4899",
] as const

export function ColorPickerPopover({
  popup,
  onAnswer,
}: {
  popup: Extract<BrowserPopup, { kind: "color" }>
  onAnswer: (answer: BrowserPopupAnswer) => void
}) {
  const _t = useT(NS)
  const popRef = React.useRef<HTMLDivElement>(null)
  const style = useClampedStyle(popup.rect, popRef)
  const initial = normalizeHexColor(popup.currentValue) ?? "#000000"
  const [color, setColor] = React.useState(initial)
  const [draft, setDraft] = React.useState(initial)

  const commit = (val = color) => {
    const clean = normalizeHexColor(val) ?? color
    onAnswer({ accept: true, value: clean })
  }

  return (
    <>
      <div className="absolute inset-0 z-30" onPointerDown={() => onAnswer({ accept: false })} />
      <div
        ref={popRef}
        role="dialog"
        aria-label={_t("picker.color")}
        onKeyDown={(e) => {
          if (e.key === "Escape") {
            e.preventDefault()
            onAnswer({ accept: false })
          } else if (e.key === "Enter") {
            e.preventDefault()
            commit(draft)
          }
        }}
        className="vtl-chip-in absolute z-40 w-56 rounded-xl border border-border bg-popover p-3 shadow-float outline-none"
        style={style}
      >
        <div className="grid grid-cols-8 gap-1.5">
          {COLOR_SWATCHES.map((swatch) => (
            <button
              key={swatch}
              type="button"
              aria-label={swatch}
              onClick={() => {
                setColor(swatch)
                setDraft(swatch)
              }}
              className={cn(
                "size-5 rounded-sm border border-border outline-none transition-transform hover:scale-110",
                color === swatch && "ring-2 ring-ring"
              )}
              style={{ backgroundColor: swatch }}
            />
          ))}
        </div>
        <div className="mt-3 flex items-center gap-2">
          <span className="size-7 shrink-0 rounded-md border border-border" style={{ backgroundColor: color }} />
          <input
            value={draft}
            aria-label={_t("picker.hex")}
            spellCheck={false}
            onChange={(e) => {
              const v = e.target.value
              setDraft(v)
              const parsed = normalizeHexColor(v)
              if (parsed) setColor(parsed)
            }}
            className="h-7 min-w-0 flex-1 rounded-md border border-border bg-background px-2 font-mono text-body text-foreground outline-none focus:border-ring"
          />
        </div>
        <div className="mt-3 flex justify-end gap-1.5">
          <Button size="sm" variant="outline" className="h-6 px-2 text-caption" onClick={() => onAnswer({ accept: false })}>
            {_t("action.cancel")}
          </Button>
          <Button size="sm" className="h-6 px-2.5 text-caption" onClick={() => commit(draft)}>
            {_t("action.ok")}
          </Button>
        </div>
      </div>
    </>
  )
}
