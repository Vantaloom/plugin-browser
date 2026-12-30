// 网页视口：一块 <canvas> 画服务送来的帧，上面一层层盖着我们画的东西（overlays.tsx）。
//   · 清晰（L48，见 frame-geometry.ts）：canvas 铺满视口，位图 = 它在屏幕上占的设备像素；视口大小与 dpr 告诉服务，
//     帧按设备像素出，1:1 贴在左上角、不缩放；窗口拖到另一块屏幕、页面缩放让 dpr 变了，重新告诉它；
//   · 输入：指针（移动节流到每帧一次）、滚轮、按键原样转给服务；文字走一个藏起来的 textarea（输入法组合完再上屏，
//     候选窗跟着网页里的光标位置），粘贴读本机剪贴板再送过去；
//   · 快捷键先归我们：Ctrl+L 地址栏、Ctrl+R / F5 刷新、Ctrl+F 查找、Alt+← / → 后退前进、Ctrl+± / 0 缩放、Esc 停止载入；
//   · 指针样式跟着网页（链接上变小手、输入框上变工字）；
//   · agent 在操作时：点画面 = 接管（这一下不传给网页），键盘不进网页；
//   · 右键菜单是我们的（先问服务指针下面是什么：链接 / 输入框）。

import * as React from "react"
import {
  ArrowLeftIcon,
  ArrowRightIcon,
  ClipboardPasteIcon,
  CopyIcon,
  ExternalLinkIcon,
  LinkIcon,
  MessageSquareQuoteIcon,
  RotateCwIcon,
} from "lucide-react"

import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "@vantaloom/ui/components/context-menu"
import { toast } from "@vantaloom/ui/components/sonner"
import { copyTextToClipboard } from "@vantaloom/ui/lib/clipboard"

import {
  type BrowserAgentAction,
  type BrowserFrame,
  type BrowserPage,
  type BrowserPointInfo,
  useBrowserSessions,
} from "../sessions/api"
import { MENU_CONTENT_CLASS } from "@vantaloom/plugin-sdk/shared/menu"
import { PanelLoadingState } from "@vantaloom/plugin-sdk/shared/loading-state"

import {
  canvasDeviceSize,
  frameDrawSize,
  type PixelSize,
  supportsDevicePixelContentBox,
  viewportForDevice,
} from "./frame-geometry"
import { AgentFrame, AgentOverlay, ControlPill, FindBar, FindHighlights, type FindRects, HoverLink, PopupLayer } from "./overlays"
import { useT } from "@vantaloom/plugin-sdk/shared/i18n"
import { NS } from "./i18n"
import {
  BUTTONS,
  ClickCountTracker,
  isClosedBitmap,
  modifiersOf,
  useDevicePixelRatio,
  VIEWPORT_THROTTLE_MS,
} from "./viewport-input"

export interface ViewportActions {
  focusAddress: () => void
  openInNewTab: (url: string) => void
  quote: (url: string) => void
  zoomBy: (step: number) => void
  zoomReset: () => void
}

export function BrowserViewport({
  page,
  active,
  findOpen,
  setFindOpen,
  nodeName,
  actions,
}: {
  page: BrowserPage
  active: boolean
  findOpen: boolean
  setFindOpen: (open: boolean) => void
  /** 不是本机时的机器名。 */
  nodeName?: string
  actions: ViewportActions
}) {
  const _t = useT(NS)
  const service = useBrowserSessions()
  const id = page.id
  const canvasRef = React.useRef<HTMLCanvasElement>(null)
  const typeRef = React.useRef<HTMLTextAreaElement>(null)
  const composingRef = React.useRef(false)
  const clickTrackerRef = React.useRef<ClickCountTracker>(new ClickCountTracker())
  const pendingMoveRef = React.useRef<{ x: number; y: number; buttons: number; modifiers: number } | null>(null)
  const dpr = useDevicePixelRatio()
  const [cursor, setCursor] = React.useState("default")
  const [hoverLink, setHoverLink] = React.useState("")
  const [caret, setCaret] = React.useState<{ x: number; y: number; width: number; height: number } | null>(null)
  const [agentAction, setAgentAction] = React.useState<BrowserAgentAction | null>(null)
  const [find, setFind] = React.useState<{ query: string; active: number; total: number; rects: FindRects }>({
    query: "",
    active: 0,
    total: 0,
    rects: [],
  })
  const [pointInfo, setPointInfo] = React.useState<BrowserPointInfo>({ editable: false })
  const [hasFrame, setHasFrame] = React.useState(false)
  const pageRef = React.useRef(page)
  pageRef.current = page

  React.useEffect(() => {
    setHasFrame(false)
    clickTrackerRef.current.reset()
  }, [id])

  // 换了网页：上一页的 agent 目标框、查找结果、链接预览都不再对得上，清掉。
  React.useEffect(() => {
    setAgentAction(null)
    setHoverLink("")
    setFind({ query: "", active: 0, total: 0, rects: [] })
  }, [page.url])

  // 画面：订上就先拿最新一帧。帧从左上角起画，同密度 1:1（见 frame-geometry.ts）；拖宽途中新帧还没来时，
  // 旧帧原样贴在左上角，不拉伸、不压扁。不清画布：静止时的无损关键帧和运动中的帧可以差最后一个像素，
  // 清了那一列就会闪；画布位图换尺寸时本来就是空的。
  const frameRef = React.useRef<BrowserFrame | null>(null)
  const paint = React.useCallback(() => {
    const canvas = canvasRef.current
    const frame = frameRef.current
    if (!canvas || !frame || isClosedBitmap(frame.image)) return
    const ctx = canvas.getContext("2d")
    if (!ctx) return
    const size = frameDrawSize(frame, window.devicePixelRatio || 1)
    ctx.imageSmoothingQuality = "high"
    ctx.drawImage(frame.image, 0, 0, size.width, size.height)
  }, [])

  React.useEffect(
    () =>
      service.onFrame(id, (frame) => {
        frameRef.current = frame
        paint()
        setHasFrame(true)
      }),
    [service, id, paint]
  )

  // 网页的短暂事件。
  React.useEffect(
    () =>
      service.onPageEvent(id, (event) => {
        if (event.type === "cursor") setCursor(event.cursor)
        else if (event.type === "hover-link") setHoverLink(event.url)
        else if (event.type === "caret") setCaret(event.rect ?? null)
        else if (event.type === "agent") setAgentAction(event.action)
        else if (event.type === "find") setFind(event)
      }),
    [service, id]
  )

  // 画布的设备像素：位图跟着改（马上用最后一帧重画），视口告诉服务——第一次马上报，之后拖宽时节流
  // （见 VIEWPORT_THROTTLE_MS），尺寸没变不报。dpr 变了（换屏、页面缩放）这里重新挂一次。
  React.useLayoutEffect(() => {
    const canvas = canvasRef.current
    if (!canvas) return
    let last = 0
    let sent = ""
    let timer: number | undefined
    let latest: { size: PixelSize; dpr: number } | null = null
    const send = () => {
      timer = undefined
      last = performance.now()
      if (!latest) return
      const key = `${latest.size.width}x${latest.size.height}@${latest.dpr}`
      if (key === sent) return
      sent = key
      service.setViewport(id, viewportForDevice(latest.size, latest.dpr))
    }
    const onResize = (entries: ResizeObserverEntry[]) => {
      const entry = entries[entries.length - 1]
      if (!entry) return
      const ratio = window.devicePixelRatio || 1
      const size = canvasDeviceSize(entry, ratio)
      if (size.width <= 0 || size.height <= 0) return
      if (canvas.width !== size.width || canvas.height !== size.height) {
        canvas.width = size.width
        canvas.height = size.height
        paint()
      }
      latest = { size, dpr: ratio }
      const wait = VIEWPORT_THROTTLE_MS - (performance.now() - last)
      window.clearTimeout(timer)
      if (wait <= 0) send()
      else timer = window.setTimeout(send, wait)
    }
    const observer = new ResizeObserver(onResize)
    observer.observe(canvas, supportsDevicePixelContentBox() ? { box: "device-pixel-content-box" } : undefined)
    return () => {
      observer.disconnect()
      window.clearTimeout(timer)
    }
  }, [service, id, dpr, paint])

  // 不在前面的标签停掉投送。
  React.useEffect(() => {
    service.setVisible(id, active)
  }, [service, id, active])

  // 滚轮：原生监听（React 的 wheel 是 passive，拦不住外层滚动）。
  React.useEffect(() => {
    const canvas = canvasRef.current
    if (!canvas) return
    const onWheel = (event: WheelEvent) => {
      event.preventDefault()
      if (pageRef.current.control === "agent") return
      const point = localPoint(event)
      const scale = event.deltaMode === 1 ? 40 : event.deltaMode === 2 ? canvas.clientHeight : 1
      service.input(id, {
        type: "wheel",
        ...point,
        deltaX: event.deltaX * scale,
        deltaY: event.deltaY * scale,
        modifiers: modifiersOf(event),
      })
    }
    canvas.addEventListener("wheel", onWheel, { passive: false })
    return () => canvas.removeEventListener("wheel", onWheel)
  }, [service, id])

  const localPoint = (event: { clientX: number; clientY: number }) => {
    const rect = canvasRef.current!.getBoundingClientRect()
    return { x: Math.round(event.clientX - rect.left), y: Math.round(event.clientY - rect.top) }
  }

  const focusTyping = () => typeRef.current?.focus({ preventScroll: true })

  const onPointerMove = (event: React.PointerEvent) => {
    if (pageRef.current.control === "agent") return
    const first = pendingMoveRef.current === null
    pendingMoveRef.current = { ...localPoint(event), buttons: event.buttons, modifiers: modifiersOf(event) }
    if (!first) return
    requestAnimationFrame(() => {
      const move = pendingMoveRef.current
      pendingMoveRef.current = null
      if (!move) return
      service.input(id, {
        type: "mouse",
        action: "move",
        x: move.x,
        y: move.y,
        button: move.buttons & 1 ? "left" : "none",
        clickCount: 0,
        modifiers: move.modifiers,
      })
    })
  }

  const onPointerDown = (event: React.PointerEvent) => {
    if (event.button === 2) return // 右键归右键菜单
    focusTyping()
    if (pageRef.current.control === "agent") {
      // agent 在操作：这一下是接管，不传给网页。
      event.preventDefault()
      service.takeOver(id)
      return
    }
    event.preventDefault()
    ;(event.target as HTMLElement).setPointerCapture?.(event.pointerId)
    const pt = localPoint(event)
    const clickCount = clickTrackerRef.current.recordDown(event.button, pt.x, pt.y)
    service.input(id, {
      type: "mouse",
      action: "down",
      ...pt,
      button: BUTTONS[event.button] ?? "left",
      clickCount,
      modifiers: modifiersOf(event),
    })
  }

  const onPointerUp = (event: React.PointerEvent) => {
    if (event.button === 2 || pageRef.current.control === "agent") return
    const pt = localPoint(event)
    const clickCount = clickTrackerRef.current.recordUp(event.button)
    service.input(id, {
      type: "mouse",
      action: "up",
      ...pt,
      button: BUTTONS[event.button] ?? "left",
      clickCount,
      modifiers: modifiersOf(event),
    })
  }

  const paste = async () => {
    try {
      const text = await navigator.clipboard.readText()
      if (text) service.input(id, { type: "text", text })
    } catch {
      toast.error(_t("clipboard.denied"))
    }
  }

  const copy = async () => {
    const text = await service.copySelection(id)
    if (text) void copyTextToClipboard(text)
  }

  const onKeyDown = (event: React.KeyboardEvent<HTMLTextAreaElement>) => {
    const mod = event.ctrlKey || event.metaKey
    const key = event.key
    const take = () => {
      event.preventDefault()
      event.stopPropagation()
    }
    // 先是我们的快捷键（不进网页）。
    if (mod && !event.shiftKey && key.toLowerCase() === "l") return take(), actions.focusAddress()
    if ((mod && key.toLowerCase() === "r") || key === "F5") return take(), service.reload(id)
    if (mod && key.toLowerCase() === "f") return take(), setFindOpen(true)
    if (event.altKey && key === "ArrowLeft") return take(), service.back(id)
    if (event.altKey && key === "ArrowRight") return take(), service.forward(id)
    if (mod && (key === "=" || key === "+")) return take(), actions.zoomBy(1)
    if (mod && key === "-") return take(), actions.zoomBy(-1)
    if (mod && key === "0") return take(), actions.zoomReset()
    if (key === "Escape" && pageRef.current.loading) return take(), service.stop(id)
    if (pageRef.current.control === "agent" || event.nativeEvent.isComposing) return
    if (mod && key.toLowerCase() === "v") return take(), void paste()
    if (mod && key.toLowerCase() === "c") void copy()
    // 可打印的字留给 input 事件（输入法组合在那边收尾），其余（功能键、组合键）原样转过去。
    if (mod || event.altKey || key.length > 1) {
      take()
      service.input(id, { type: "key", action: "down", key, code: event.code, modifiers: modifiersOf(event) })
    }
  }

  const onKeyUp = (event: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (pageRef.current.control === "agent" || event.nativeEvent.isComposing) return
    if (event.ctrlKey || event.metaKey || event.altKey || event.key.length > 1) {
      service.input(id, { type: "key", action: "up", key: event.key, code: event.code, modifiers: modifiersOf(event) })
    }
  }

  const flushTyped = () => {
    const box = typeRef.current
    if (!box || composingRef.current || !box.value) return
    if (pageRef.current.control !== "agent") service.input(id, { type: "text", text: box.value })
    box.value = ""
  }

  const typingStyle: React.CSSProperties = caret
    ? { left: caret.x, top: caret.y, height: caret.height }
    : { left: 0, top: 0, height: 16 }

  return (
    <div className="relative min-h-0 flex-1 overflow-hidden bg-background">
      <ContextMenu
        onOpenChange={(open) => {
          if (!open) focusTyping()
        }}
      >
        <ContextMenuTrigger asChild>
          <canvas
            ref={canvasRef}
            aria-label={_t("viewport.canvasAria", { title: page.title || page.url })}
            className="absolute top-0 left-0 size-full touch-none"
            style={{ cursor: page.control === "agent" ? "default" : cursor }}
            onPointerMove={onPointerMove}
            onPointerDown={onPointerDown}
            onPointerUp={onPointerUp}
            onAuxClick={(event) => event.preventDefault()}
            onPointerLeave={() => {
              setHoverLink("")
              service.input(id, { type: "leave" })
            }}
            onContextMenu={(event) => {
              const point = localPoint(event)
              setPointInfo({ editable: false })
              void service.inspectPoint(id, point.x, point.y).then(setPointInfo)
            }}
          />
        </ContextMenuTrigger>
        <ContextMenuContent menuTarget={{ kind: "browser.viewport", id: page.id }} className={MENU_CONTENT_CLASS}>
          {pointInfo.link ? (
            <>
              <ContextMenuItem onSelect={() => actions.openInNewTab(pointInfo.link!)}>
                <ExternalLinkIcon />
                {_t("ctx.openLinkNewTab")}</ContextMenuItem>
              <ContextMenuItem
                onSelect={() =>
                  void copyTextToClipboard(pointInfo.link!).then((ok) => (ok ? toast(_t("copy.copiedLinkUrl")) : toast.error(_t("copy.failed"))))
                }
              >
                <LinkIcon />
                {_t("copy.linkUrl")}</ContextMenuItem>
              <ContextMenuSeparator />
            </>
          ) : null}
          {pointInfo.editable ? (
            <>
              <ContextMenuItem onSelect={() => void paste()}>
                <ClipboardPasteIcon />
                {_t("action.paste")}</ContextMenuItem>
              <ContextMenuSeparator />
            </>
          ) : null}
          <ContextMenuItem disabled={!page.canGoBack} onSelect={() => service.back(id)}>
            <ArrowLeftIcon />
            {_t("nav.back")}</ContextMenuItem>
          <ContextMenuItem disabled={!page.canGoForward} onSelect={() => service.forward(id)}>
            <ArrowRightIcon />
            {_t("nav.forward")}</ContextMenuItem>
          <ContextMenuItem onSelect={() => service.reload(id)}>
            <RotateCwIcon />
            {_t("action.reload")}</ContextMenuItem>
          <ContextMenuSeparator />
          <ContextMenuItem
            onSelect={() => void copyTextToClipboard(page.url).then((ok) => (ok ? toast(_t("copy.copiedUrl")) : toast.error(_t("copy.failed"))))}
          >
            <CopyIcon />
            {_t("copy.url")}</ContextMenuItem>
          <ContextMenuItem onSelect={() => actions.quote(page.url)}>
            <MessageSquareQuoteIcon />
            {_t("action.quoteInChat")}</ContextMenuItem>
        </ContextMenuContent>
      </ContextMenu>

      {/* control-allow: 打字用的输入框，看不见，跟着网页里的光标走（输入法候选窗就出在那儿）。 */}
      <textarea
        ref={typeRef}
        aria-label={_t("viewport.inputAria")}
        autoComplete="off"
        autoCorrect="off"
        spellCheck={false}
        className="pointer-events-none absolute w-px resize-none overflow-hidden border-0 bg-transparent p-0 text-transparent caret-transparent opacity-0 outline-none"
        style={typingStyle}
        onKeyDown={onKeyDown}
        onKeyUp={onKeyUp}
        onInput={flushTyped}
        onCompositionStart={() => {
          composingRef.current = true
        }}
        onCompositionEnd={() => {
          composingRef.current = false
          flushTyped()
        }}
      />

      <FindHighlights rects={findOpen ? find.rects : []} />
      {!hasFrame && page.loading ? (
        <PanelLoadingState
          label={page.title || page.url}
          loaded={page.progress > 0 ? Math.round(page.progress * 100) : undefined}
          total={page.progress > 0 ? 100 : undefined}
          delayMs={60}
          className="pointer-events-none absolute inset-0 z-10 bg-background"
        />
      ) : null}
      <AgentOverlay action={agentAction} control={page.control} />
      {page.control !== "idle" ? <AgentFrame paused={page.control === "human" || !page.agentBusy} /> : null}
      <ControlPill
        page={page}
        onTakeOver={() => service.takeOver(id)}
        onHandBack={() => service.handBack(id)}
        onRelease={() => service.release(id)}
      />
      {page.control !== "agent" ? <HoverLink url={hoverLink} /> : null}
      {findOpen ? (
        <FindBar
          result={find}
          onSearch={(query, backwards) => {
            if (query) service.find(id, query, { backwards })
            else service.stopFind(id)
          }}
          onClose={() => {
            service.stopFind(id)
            setFindOpen(false)
            focusTyping()
          }}
        />
      ) : null}
      <PopupLayer
        popups={page.popups}
        nodeName={nodeName}
        belowPill={page.control !== "idle"}
        onAnswer={(popupId, answer) => {
          service.answerPopup(id, popupId, answer)
          focusTyping()
        }}
      />
    </div>
  )
}
