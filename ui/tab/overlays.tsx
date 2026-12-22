// 盖在网页画面上的那几层（都是我们画的，网页里没有）：
//   · agent：光标（带一句话的气泡）、目标框、点击涟漪；视口四周的呼吸边框与顶上的胶囊（我来操作 / 交还 / 取消接管）；
//   · 指针下链接的网址（左下角）；网页内查找的高亮框与查找条；
//   · 网页要用户回应的东西：对话框（alert / confirm / prompt）、权限气泡、下拉框、选文件；agent 要用你的登录状态（共享气泡）。

import * as React from "react"
import {
  BellIcon,
  BotIcon,
  CameraIcon,
  ChevronDownIcon,
  ChevronUpIcon,
  ClipboardIcon,
  FileUpIcon,
  HandIcon,
  MapPinIcon,
  MicIcon,
  XIcon,
} from "lucide-react"

import { Button } from "@vantaloom/ui/components/button"
import { cn } from "@vantaloom/ui/lib/utils"
import { Hint } from "@vantaloom/plugin-sdk/shared/hint"

import type {
  BrowserAgentAction,
  BrowserControl,
  BrowserPage,
  BrowserPopup,
  BrowserPopupAnswer,
} from "../sessions/api"
import { TabHeaderButton } from "@vantaloom/plugin-sdk/shared/tab-header"
import { useT, useTranslateLabel } from "@vantaloom/plugin-sdk/shared/i18n"
import { agentActionBubble } from "./agent-action-bubble"
import { NS, MESSAGES } from "./i18n"
import { ColorPickerPopover, DateTimePickerPopover, SelectList } from "./picker-overlays"

/* -------------------------------------------------------------------------- */
/* agent                                                                         */
/* -------------------------------------------------------------------------- */

/** agent 的光标：紫色箭头 + 右下一个气泡。 */
function AgentCursor() {
  return (
    <svg width="20" height="22" viewBox="0 0 20 22" aria-hidden className="drop-shadow-sm">
      <path
        d="M2 1.5 L2 17.5 L6.4 13.6 L9.3 20 L12.2 18.7 L9.4 12.4 L15.5 12.4 Z"
        fill="var(--color-vivid-violet)"
        stroke="white"
        strokeWidth="1.5"
        strokeLinejoin="round"
      />
    </svg>
  )
}

export function AgentOverlay({ action, control }: { action: BrowserAgentAction | null; control: BrowserControl }) {
  useT(NS) // 跟着语言切换重画气泡
  // agent 停手（idle）后光标再留一会儿，然后淡掉。
  const [visible, setVisible] = React.useState(false)
  React.useEffect(() => {
    if (control !== "idle" && action) {
      setVisible(true)
      return
    }
    const timer = window.setTimeout(() => setVisible(false), 1200)
    return () => window.clearTimeout(timer)
  }, [action, control])
  if (!action) return null
  const bubble = agentActionBubble(action)
  const showBox = action.bbox && action.type !== "scroll"
  return (
    <div aria-hidden className="pointer-events-none absolute inset-0 overflow-hidden">
      {showBox && action.bbox ? (
        <div
          className="vtl-browser-agent-bbox"
          style={{
            left: action.bbox.x - 3,
            top: action.bbox.y - 3,
            width: action.bbox.width + 6,
            height: action.bbox.height + 6,
            opacity: visible ? 1 : 0,
          }}
        />
      ) : null}
      {action.type === "click" ? (
        <span key={action.id} className="vtl-browser-ripple" style={{ left: action.x, top: action.y }} />
      ) : null}
      <div
        className="vtl-browser-agent-cursor"
        style={{ transform: `translate(${action.x - 2}px, ${action.y - 1}px)`, opacity: visible ? 1 : 0 }}
      >
        <AgentCursor />
        {bubble ? (
          <span className="absolute top-5 left-4 max-w-64 truncate rounded-md bg-vivid-violet px-2 py-0.5 text-label whitespace-nowrap text-white shadow-raised">
            {bubble}
          </span>
        ) : null}
      </div>
    </div>
  )
}

const PILL_BUTTON =
  "vtl-press flex h-6 items-center gap-1 rounded-full px-2 text-muted-foreground outline-none hover:bg-muted hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/40 [&_svg]:size-3.5"

/**
 * 网页四周那圈橙金内边框（agent 接管着这个网页）。浏览器标签在主画布卡片的角上时，卡片那个角是圆的、会把方框的角裁掉：
 * 量出这个视口哪几个角正好压在卡片的角上，那几个角跟着圆（卡片里面的半径 = 外半径 − 卡片描边），其余是直角。
 */
export function AgentFrame({ paused }: { paused: boolean }) {
  const ref = React.useRef<HTMLDivElement>(null)
  const [radius, setRadius] = React.useState("0px")
  React.useLayoutEffect(() => {
    const el = ref.current
    const card = el?.closest<HTMLElement>("[data-stage-card]")
    if (!el || !card) return
    const measure = () => setRadius(clipRadii(el, card))
    measure()
    const observer = new ResizeObserver(measure)
    observer.observe(el)
    observer.observe(card)
    // 内侧栏停靠 / 收起时卡片的圆角有个过渡：过渡完再量一次。
    card.addEventListener("transitionend", measure)
    return () => {
      observer.disconnect()
      card.removeEventListener("transitionend", measure)
    }
  }, [])
  return <div ref={ref} className="vtl-browser-agent-frame" data-paused={paused ? "" : undefined} style={{ borderRadius: radius }} />
}

function clipRadii(el: HTMLElement, card: HTMLElement): string {
  const a = el.getBoundingClientRect()
  const b = card.getBoundingClientRect()
  const cs = getComputedStyle(card)
  const bt = parseFloat(cs.borderTopWidth) || 0
  const br = parseFloat(cs.borderRightWidth) || 0
  const bb = parseFloat(cs.borderBottomWidth) || 0
  const bl = parseFloat(cs.borderLeftWidth) || 0
  const near = (x: number, y: number) => Math.abs(x - y) <= 1.5
  const left = near(a.left, b.left + bl)
  const right = near(a.right, b.right - br)
  const top = near(a.top, b.top + bt)
  const bottom = near(a.bottom, b.bottom - bb)
  const corner = (hit: boolean, outer: string, border: number) => (hit ? Math.max(0, (parseFloat(outer) || 0) - border) : 0)
  const tl = corner(left && top, cs.borderTopLeftRadius, Math.max(bl, bt))
  const tr = corner(right && top, cs.borderTopRightRadius, Math.max(br, bt))
  const brr = corner(right && bottom, cs.borderBottomRightRadius, Math.max(br, bb))
  const blr = corner(left && bottom, cs.borderBottomLeftRadius, Math.max(bl, bb))
  return `${tl}px ${tr}px ${brr}px ${blr}px`
}

/** 视口顶上的胶囊：agent 在操作（我来操作 = 临时自己来，点画面也一样）/ 你在操作（交还）；两种都能取消 agent 接管。 */
export function ControlPill({
  page,
  onHandBack,
  onTakeOver,
  onRelease,
}: {
  page: BrowserPage
  onHandBack: () => void
  onTakeOver: () => void
  onRelease: () => void
}) {
  const _t = useT(NS)
  if (page.control === "idle") return null
  const agent = page.control === "agent"
  const name = page.agentName ?? "Agent"
  const release = (
    <Hint label={_t("takeover.release")} side="bottom">
      <button type="button" onClick={onRelease} className={PILL_BUTTON}>
        <XIcon />
        {_t("takeover.cancel")}</button>
    </Hint>
  )
  return (
    <div className="pointer-events-none absolute inset-x-0 top-2 z-20 flex justify-center">
      <div className="vtl-chip-in vtl-agent-outline pointer-events-auto flex h-8 items-center gap-2 rounded-full pr-1 pl-3 text-label text-foreground shadow-float backdrop-blur">
        {agent ? (
          <>
            <span className="relative flex size-2">
              {page.agentBusy ? <span className="vtl-agent-dot absolute inset-0 animate-ping rounded-full opacity-60" /> : null}
              <span className="vtl-agent-dot relative size-2 rounded-full" />
            </span>
            <span className="whitespace-nowrap">{name}  {_t(page.agentBusy ? "takeover.operating" : "takeover.holding")}</span>
            <Hint label={_t("takeover.pauseAgent")} side="bottom">
              <button type="button" onClick={onTakeOver} className={PILL_BUTTON}>
                <HandIcon />
                {_t("takeover.takeOver")}</button>
            </Hint>
            {release}
          </>
        ) : (
          <>
            <HandIcon className="size-3.5 text-muted-foreground" />
            <span className="whitespace-nowrap">{_t("takeover.youControl")}{name}  {_t("takeover.waiting")}</span>
            <button
              type="button"
              onClick={onHandBack}
              className="vtl-press flex h-6 items-center gap-1 rounded-full bg-vivid-violet px-2.5 text-white outline-none hover:bg-vivid-violet/90 focus-visible:ring-2 focus-visible:ring-ring/40 [&_svg]:size-3.5"
            >
              <BotIcon />
              {_t("takeover.handBack")}</button>
            {release}
          </>
        )}
      </div>
    </div>
  )
}

/* -------------------------------------------------------------------------- */
/* 链接预览、查找                                                                */
/* -------------------------------------------------------------------------- */

export function HoverLink({ url }: { url: string }) {
  if (!url) return null
  return (
    <div className="pointer-events-none absolute bottom-0 left-0 z-10 max-w-[60%] truncate rounded-tr-md border-t border-r border-border bg-popover px-2 py-0.5 text-caption text-muted-foreground">
      {url}
    </div>
  )
}

export type FindRects = ReadonlyArray<{ x: number; y: number; width: number; height: number; active: boolean }>

export function FindHighlights({ rects }: { rects: FindRects }) {
  if (!rects.length) return null
  return (
    <div aria-hidden className="pointer-events-none absolute inset-0 overflow-hidden">
      {rects.map((rect, index) => (
        <span
          key={index}
          className={cn("absolute rounded-xs", rect.active ? "bg-warning/60 ring-1 ring-warning" : "bg-warning/30")}
          style={{ left: rect.x - 1, top: rect.y - 1, width: rect.width + 2, height: rect.height + 2 }}
        />
      ))}
    </div>
  )
}

export function FindBar({
  result,
  onSearch,
  onClose,
}: {
  result: { active: number; total: number; query: string }
  onSearch: (query: string, backwards: boolean) => void
  onClose: () => void
}) {
  const _t = useT(NS)
  const [query, setQuery] = React.useState(result.query)
  return (
    <div className="vtl-chip-in absolute top-2 right-3 z-30 flex h-9 items-center gap-0.5 rounded-lg border border-border bg-popover pr-1 pl-2.5 shadow-float">
      <input
        autoFocus
        value={query}
        onChange={(event) => {
          setQuery(event.target.value)
          onSearch(event.target.value, false)
        }}
        onKeyDown={(event) => {
          if (event.key === "Enter") {
            event.preventDefault()
            onSearch(query, event.shiftKey)
          } else if (event.key === "Escape") {
            event.preventDefault()
            onClose()
          }
        }}
        placeholder={_t("find.placeholder")}
        aria-label={_t("find.placeholder")}
        className="w-44 bg-transparent text-body text-foreground outline-none select-text placeholder:text-muted-foreground"
      />
      <span className="min-w-10 text-right text-label text-muted-foreground tabular-nums">
        {query ? `${result.active}/${result.total}` : ""}
      </span>
      <TabHeaderButton label={_t("find.prev")} disabled={!result.total} onClick={() => onSearch(query, true)}>
        <ChevronUpIcon />
      </TabHeaderButton>
      <TabHeaderButton label={_t("find.next")} disabled={!result.total} onClick={() => onSearch(query, false)}>
        <ChevronDownIcon />
      </TabHeaderButton>
      <TabHeaderButton label={_t("find.close")} onClick={onClose}>
        <XIcon />
      </TabHeaderButton>
    </div>
  )
}

/* -------------------------------------------------------------------------- */
/* 网页要用户回应的东西                                                          */
/* -------------------------------------------------------------------------- */

type Answer = BrowserPopupAnswer

const PERMISSION_TEXT: Record<Extract<BrowserPopup, { kind: "permission" }>["permission"], { text: string; Icon: React.ComponentType<{ className?: string }> }> = {
  notifications: { text: MESSAGES.zh["perm.notifications"], Icon: BellIcon },
  geolocation: { text: MESSAGES.zh["perm.geolocation"], Icon: MapPinIcon },
  camera: { text: MESSAGES.zh["perm.camera"], Icon: CameraIcon },
  microphone: { text: MESSAGES.zh["perm.microphone"], Icon: MicIcon },
  clipboard: { text: MESSAGES.zh["perm.clipboard"], Icon: ClipboardIcon },
}

function DialogCard({ popup, onAnswer }: { popup: Extract<BrowserPopup, { kind: "dialog" }>; onAnswer: (answer: Answer) => void }) {
  const _t = useT(NS)
  const [value, setValue] = React.useState(popup.defaultValue ?? "")
  const confirm = () => onAnswer({ accept: true, value })
  const cancel = () => onAnswer({ accept: false })
  return (
    <div
      role="alertdialog"
      aria-label={_t("dialog.originSays", { origin: popup.origin })}
      onKeyDown={(event) => {
        if (event.key === "Enter") {
          event.preventDefault()
          confirm()
        } else if (event.key === "Escape" && popup.type !== "alert") {
          event.preventDefault()
          cancel()
        }
      }}
      className="w-80 max-w-[calc(100%-2rem)] rounded-xl border border-border bg-popover p-4 shadow-overlay"
    >
      <div className="text-label text-muted-foreground">{popup.origin}  {_t("dialog.says")}</div>
      <p className="mt-1.5 text-body break-words whitespace-pre-wrap text-foreground select-text">{popup.message}</p>
      {popup.type === "prompt" ? (
        <input
          autoFocus
          value={value}
          onChange={(event) => setValue(event.target.value)}
          aria-label={_t("dialog.input")}
          className="mt-3 h-8 w-full rounded-md border border-border bg-background px-2.5 text-body text-foreground outline-none select-text focus:border-ring"
        />
      ) : null}
      <div className="mt-4 flex justify-end gap-2">
        {popup.type !== "alert" ? (
          <Button size="sm" variant="outline" onClick={cancel}>
            {_t("action.cancel")}</Button>
        ) : null}
        <Button size="sm" autoFocus={popup.type !== "prompt"} onClick={confirm}>
          {popup.type === "beforeunload" ? _t("action.leave") : _t("action.ok")}
        </Button>
      </div>
    </div>
  )
}

function FileChooserCard({
  popup,
  nodeName,
  onAnswer,
}: {
  popup: Extract<BrowserPopup, { kind: "file-chooser" }>
  nodeName?: string
  onAnswer: (answer: Answer) => void
}) {
  const _t = useT(NS)
  const inputRef = React.useRef<HTMLInputElement>(null)
  return (
    <div role="dialog" aria-label={_t("upload.title")} className="w-80 max-w-[calc(100%-2rem)] rounded-xl border border-border bg-popover p-4 shadow-overlay">
      <div className="flex items-center gap-2 text-body font-medium text-foreground">
        <FileUpIcon className="size-4 text-muted-foreground" />
        {popup.origin}  {_t("upload.subtitle")}</div>
      {nodeName ? (
        <p className="mt-1.5 text-label text-muted-foreground">{_t("upload.transferPrefix")} {nodeName}  {_t("upload.transferSuffix")}</p>
      ) : null}
      <input
        ref={inputRef}
        type="file"
        multiple={popup.multiple}
        accept={popup.accept}
        className="hidden"
        onChange={(event) => {
          const files = [...(event.target.files ?? [])]
          if (files.length) onAnswer({ accept: true, files })
        }}
      />
      <div className="mt-4 flex justify-end gap-2">
        <Button size="sm" variant="outline" onClick={() => onAnswer({ accept: false })}>
          {_t("action.cancel")}</Button>
        <Button size="sm" autoFocus onClick={() => inputRef.current?.click()}>
          {_t("upload.choose")}</Button>
      </div>
    </div>
  )
}

function PermissionBubble({
  popup,
  onAnswer,
}: {
  popup: Extract<BrowserPopup, { kind: "permission" }>
  onAnswer: (answer: Answer) => void
}) {
  const _t = useT(NS)
  const tl = useTranslateLabel()
  const { text, Icon } = PERMISSION_TEXT[popup.permission]
  const permText = tl(text)
  return (
    <div role="dialog" aria-label={_t("perm.originWants", { origin: popup.origin, text: permText })} className="vtl-chip-in w-72 rounded-xl border border-border bg-popover p-3 shadow-float">
      <div className="flex items-start gap-2">
        <div className="min-w-0 flex-1">
          <div className="truncate text-body text-foreground">{popup.origin}  {_t("perm.wants")}</div>
          <div className="mt-1 flex items-center gap-1.5 text-body text-muted-foreground">
            <Icon className="size-4 shrink-0" />
            {permText}
          </div>
        </div>
        <TabHeaderButton label={_t("action.dismissOnce")} className="-mt-1 -mr-1 size-6" onClick={() => onAnswer({ accept: false })}>
          <XIcon />
        </TabHeaderButton>
      </div>
      <div className="mt-3 flex justify-end gap-2">
        <Button size="sm" variant="outline" onClick={() => onAnswer({ accept: false })}>
          {_t("action.deny")}</Button>
        <Button size="sm" onClick={() => onAnswer({ accept: true })}>
          {_t("action.allow")}</Button>
      </div>
    </div>
  )
}

/** 网页正在等的回应：对话框和选文件是模态（只挡这个视口），权限是左上角的气泡，下拉框 / 日期时间 / 颜色选择器贴着控件位置。 */
export function PopupLayer({
  popups,
  nodeName,
  belowPill,
  onAnswer,
}: {
  popups: readonly BrowserPopup[]
  /** 不是本机时写机器名（选文件要先传过去）。 */
  nodeName?: string
  /** 视口顶上有 agent 的胶囊：气泡往下让出它。 */
  belowPill?: boolean
  onAnswer: (popupId: string, answer: Answer) => void
}) {
  const modal = popups.find((popup) => popup.kind === "dialog" || popup.kind === "file-chooser")
  const permission = popups.find((popup) => popup.kind === "permission")
  const select = popups.find((popup) => popup.kind === "select")
  const dateTime = popups.find((popup) => popup.kind === "date-time")
  const color = popups.find((popup) => popup.kind === "color")
  return (
    <>
      {select && !modal ? <SelectList key={select.id} popup={select} onAnswer={(answer) => onAnswer(select.id, answer)} /> : null}
      {dateTime && !modal ? (
        <DateTimePickerPopover key={dateTime.id} popup={dateTime} onAnswer={(answer) => onAnswer(dateTime.id, answer)} />
      ) : null}
      {color && !modal ? (
        <ColorPickerPopover key={color.id} popup={color} onAnswer={(answer) => onAnswer(color.id, answer)} />
      ) : null}
      {permission ? (
        <div className={cn("absolute left-2 z-30 flex flex-col gap-2", belowPill ? "top-12" : "top-2")}>
          <PermissionBubble key={permission.id} popup={permission} onAnswer={(answer) => onAnswer(permission.id, answer)} />
        </div>
      ) : null}
      {modal ? (
        <div className="vtl-fade-in absolute inset-0 z-40 grid place-items-center bg-black/25">
          {modal.kind === "dialog" ? (
            <DialogCard key={modal.id} popup={modal} onAnswer={(answer) => onAnswer(modal.id, answer)} />
          ) : (
            <FileChooserCard key={modal.id} popup={modal} nodeName={nodeName} onAnswer={(answer) => onAnswer(modal.id, answer)} />
          )}
        </div>
      ) : null}
    </>
  )
}
