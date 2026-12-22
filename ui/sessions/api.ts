// 浏览器服务的契约（Cordis 服务 `browserSessions`）。设计稿与后端计划：docs/research/v3-browser-2026-12/README.md。
//
// 分三层（不改 Chromium）：
//   · 网页视口——某台机器上的 Chromium 只吐画面（无头 / 无边框），经 onFrame 一帧帧送来，前端画进 <canvas>；
//   · 壳层——标签、地址栏、前进后退、对话框、权限、下拉框、查找、右键菜单、下载、内核准备……全部前端自己画；
//   · Agent 反馈——agent 的鼠标、点击涟漪、目标框、接管状态，是盖在视口上的透明层（onPageEvent 的 agent 事件）。
// 一个网页 = 我们自己的一个标签（不在 Chromium 里管标签）；网页里 target=_blank / window.open 开出的新网页由服务通知
// （事件 browser/page-opened），界面给它开一个标签。本机和别的机器走同一份契约（nodeId 不同）。
//
// 坐标约定：契约上的坐标一律是**视口的 CSS 像素**（左上角为 0，和用户看到的画面一一对应；缩放、滚动由服务换算）。
//
// 2026-12-02 用户拍板的四条（后端计划 §7）：
//   · 一台机器一个 Chromium，agent 的浏览器工具和看得见的标签共用它；agent 接管着的网页，网页四周与标签上各有一圈边框，
//     用户关不掉它——先「取消 agent 接管」（release）才能关；网页意外没了（崩溃、整个浏览器退出、Vantaloom 重启）agent 收到信；
//   · 默认搜索引擎进设置，能加自定义的（settings / updateSettings）；
//   · 浏览数据默认隔离、按需共享：你自己开的网页用「你的」，agent 开的用这个会话的 agent 自己的；agent 要用你在某个网站的
//     登录状态时经审批门问你（H5，审批卡），你也能在网站信息里主动共享，随时取消（shares / share / revokeShare）；
//   · 整个浏览器是一个插件：agent 的浏览器工具都由它提供，「共享登录状态」也是其中一个工具。
//
// 实现：service/browser-sessions-service.ts 连本插件的后端（真 Chromium + CDP）。agent 的浏览器工具
// （vantaloom_browser_*，同一个 Go 插件经 harness 提供给所有智能体）操作的就是这些网页：开网页即开标签、每个动作先发
// agent 事件（光标、目标框、气泡、涟漪），网页的 agentBusy 告诉界面它此刻是不是在动。规格：
// docs/research/v3-roadmap-2026-12/L19-agent-browser-should.md。

import * as React from "react"

import { useManagedPlugins, useWorkbench } from "@vantaloom/workbench-kernel"

import {
  BUILTIN_SEARCH_ENGINES,
  currentSearchEngine,
  displayUrl,
  hostOf,
  MODIFIER,
  pageTitle,
  searchEnginesOf,
  searchUrl,
  siteOf,
} from "./url-helpers"

export {
  BUILTIN_SEARCH_ENGINES,
  currentSearchEngine,
  displayUrl,
  hostOf,
  MODIFIER,
  pageTitle,
  searchEnginesOf,
  searchUrl,
  siteOf,
}

export const BROWSER_SESSIONS_SERVICE = "browserSessions"

/** 能开网页的机器（本机是 0 号节点）。 */
export interface BrowserNode {
  id: string
  name: string
  local: boolean
  online: boolean
}

/** 一台机器上浏览器内核的状态：第一次在这台机器上开网页时才准备（优先用装好的 Chrome / Edge，没有再下载）。 */
export type BrowserKernel =
  | { state: "unknown" }
  | { state: "starting"; product: string }
  | { state: "ready"; product: string; version: string; source: "system" | "downloaded" | "custom" }
  | {
      state: "downloading"
      product: string
      version: string
      received: number
      total: number
      bytesPerSecond: number
      /** 从哪下的（官方源 / 镜像）。 */
      source: string
    }
  | { state: "missing-libs"; libraries: readonly string[]; command: string }
  | { state: "failed"; message: string }
  | { state: "offline" }

/**
 * 谁在操作这个网页：idle 没有 agent 接管 · agent agent 接管着、正在操作 · human agent 接管着、你临时自己来（agent 在等）。
 * 不是 idle 的网页关不掉：先 release（取消 agent 接管，agent 收到信）。
 */
export type BrowserControl = "idle" | "agent" | "human"

/**
 * 网页用哪份浏览数据（Cookie、登录状态、本地存储）：
 *   personal 你的——你自己开的网页都用它，所有会话共用（你在哪登录过，这里就是登录着的）；
 *   isolated 这个会话的 agent 自己的——agent 开的网页用它，和你、和别的会话都隔开；你共享给它的网站登录状态会拷进来。
 * 网页里开出来的新窗口跟着打开它的那个网页。
 */
export type BrowserProfile = "personal" | "isolated"

/** 你把某个网站的登录状态共享给了某个会话的 agent（拷进它的浏览数据；取消就从里面删掉）。 */
export interface BrowserShare {
  id: string
  conversationId: string
  /** 网站（可注册域名，github.com）：连同子域名。 */
  site: string
  grantedAt: number
  /** agent 用共享工具问来的，还是你在网站信息里主动给的。 */
  via: "agent" | "user"
}

/** 搜索引擎：url 里的 %s 换成搜索词。 */
export interface SearchEngine {
  id: string
  name: string
  url: string
}

/** 浏览器设置（存在运行时的配置里，agent 的浏览器工具拿搜索词开网页时用同一个搜索引擎）。 */
export interface BrowserSettings {
  /** 默认搜索引擎的 id（内置的或自定义的）。 */
  searchEngine: string
  customEngines: readonly SearchEngine[]
}

export type BrowserSecurity = "secure" | "insecure" | "local" | "internal"

/** 网页里 Chromium 不会画进画面、要我们画的那些东西。 */
export type BrowserPopup =
  | {
      kind: "dialog"
      id: string
      type: "alert" | "confirm" | "prompt" | "beforeunload"
      message: string
      defaultValue?: string
      origin: string
    }
  | {
      kind: "permission"
      id: string
      origin: string
      permission: "notifications" | "geolocation" | "camera" | "microphone" | "clipboard"
    }
  | {
      kind: "select"
      id: string
      /** 视口 CSS 像素。 */
      rect: { x: number; y: number; width: number; height: number }
      options: ReadonlyArray<{ label: string; disabled?: boolean; isGroup?: boolean }>
      selectedIndex: number
      multiple?: boolean
      selectedIndices?: readonly number[]
    }
  | { kind: "file-chooser"; id: string; multiple: boolean; accept?: string; origin: string }
  | {
      kind: "date-time"
      id: string
      rect: { x: number; y: number; width: number; height: number }
      inputType: "date" | "time" | "datetime-local" | "month" | "week"
      currentValue: string
      minValue?: string
      maxValue?: string
      stepValue?: string
    }
  | {
      kind: "color"
      id: string
      rect: { x: number; y: number; width: number; height: number }
      currentValue: string
    }

export interface BrowserPopupAnswer {
  accept: boolean
  value?: string
  index?: number
  indices?: readonly number[]
  files?: readonly File[]
}

export interface BrowserTransportStats {
  /** 最近滚动窗口内的实时字节速率（B/s）；页面静止无新帧时归零。 */
  bytesPerSecond: number
  /** 最近滚动窗口内的实时画面帧率（fps）；页面静止无新帧时归零。 */
  fps: number
  /** 丢帧/跳帧率百分比（0..100）。 */
  dropRatePercent: number
  /** 最近一次画面投送到前端 ACK 的往返延迟（ms）；尚未测得时为 null。 */
  rttMs: number | null
  /** 是否已收到过至少一帧画面，以及最近一帧格式（运动 JPEG / 静止无损 PNG）。 */
  hasReceivedFrame: boolean
  lastMimeType: "image/jpeg" | "image/png" | null
}

export interface BrowserPage {
  /** CDP 的 target id。 */
  id: string
  nodeId: string
  /** 在哪个会话里开的（右侧标签页的组）。 */
  conversationId: string
  /** 空串 = 新标签页（我们自己画的起始页，不是网页）。 */
  url: string
  title: string
  /** 图标（data / http URL）；没有为空。 */
  favicon?: string
  loading: boolean
  /** 0..1，载入中才有意义。 */
  progress: number
  canGoBack: boolean
  canGoForward: boolean
  security: BrowserSecurity
  /** 1 = 100%。 */
  zoom: number
  control: BrowserControl
  /** 谁在自动操作（agent 的名字）。 */
  agentName?: string
  /** agent 的浏览器工具此刻正在这个网页上执行（control 为 agent 时才有意义）；否则网页只是还归 agent。 */
  agentBusy: boolean
  profile: BrowserProfile
  /** 渲染进程崩了；browser = 整个浏览器退出了（这台机器上的网页全没了）。 */
  crashed: boolean
  crashReason?: "page" | "browser"
  /** 谁打开的它（网页里 target=_blank / window.open）。 */
  openerId?: string
  /** 正在等用户回应的东西（对话框、权限、下拉框、选文件），先来的在前。 */
  popups: readonly BrowserPopup[]
}

export interface BrowserFrame {
  /** 一帧画面，按工作台报的 dpr 出的设备像素（规格 L48）。 */
  image: CanvasImageSource
  /** 图像像素。 */
  width: number
  height: number
  /** 这帧的密度（图像像素 ÷ CSS 像素）：网页视口 = width / dpr × height / dpr CSS 像素。 */
  dpr: number
}

/** agent 的一个动作（叠加层据此画光标、涟漪、目标框、气泡）。坐标是视口 CSS 像素。 */
export interface BrowserAgentAction {
  id: string
  type: "move" | "click" | "type" | "scroll" | "key" | "select"
  x: number
  y: number
  /** 目标元素的框。 */
  bbox?: { x: number; y: number; width: number; height: number }
  /** 动作的对象：元素的名字、输入的文字、按的键、选中的项（气泡的整句话由界面按 type 拼成用户的语言）。 */
  label?: string
}

/** 网页的短暂事件（不进元信息快照，按页订阅）。 */
export type BrowserPageEvent =
  | { type: "cursor"; cursor: string }
  /** 指针下面的链接（底部左下角显示网址）；离开时 url 为空。 */
  | { type: "hover-link"; url: string }
  /** 输入焦点的光标位置（输入法候选窗跟着它）；没有焦点为空。 */
  | { type: "caret"; rect?: { x: number; y: number; width: number; height: number } }
  | { type: "agent"; action: BrowserAgentAction }
  /** 查找结果：第几个 / 共几个，和这一屏里每个匹配的框（查找高亮由我们画）。 */
  | {
      type: "find"
      query: string
      active: number
      total: number
      rects: ReadonlyArray<{ x: number; y: number; width: number; height: number; active: boolean }>
    }

export type BrowserInput =
  | {
      type: "mouse"
      action: "move" | "down" | "up"
      x: number
      y: number
      button: "none" | "left" | "middle" | "right"
      clickCount: number
      modifiers: number
    }
  | { type: "wheel"; x: number; y: number; deltaX: number; deltaY: number; modifiers: number }
  | { type: "key"; action: "down" | "up"; key: string; code: string; modifiers: number }
  /** 输入法上屏 / 粘贴的整段文字。 */
  | { type: "text"; text: string }
  | { type: "leave" }

/** 右键菜单要知道的「指针下面是什么」。 */
export interface BrowserPointInfo {
  link?: string
  editable: boolean
  selection?: string
}

export interface BrowserDownload {
  id: string
  pageId: string
  conversationId: string
  nodeId: string
  fileName: string
  received: number
  total: number
  state: "progress" | "done" | "failed" | "canceled"
  /** 存在那台机器上的完整路径。 */
  path: string
}

/** 地址栏的候选：历史、开着的网页。 */
export interface BrowserSuggestion {
  kind: "history" | "open-page"
  url: string
  title: string
  favicon?: string
  /** open-page：切过去的那个网页。 */
  pageId?: string
}

export interface BrowserOpenOptions {
  url?: string
  nodeId?: string
  openerId?: string
  /** 默认 personal（你开的）；agent 的工具开的是 isolated；有 openerId 时跟着打开它的网页。 */
  profile?: BrowserProfile
}

export interface BrowserSessionsService {
  /** 返回按指定机器 `nodeId` 作用域化的浏览器会话服务视图（本机直接返回自身）。 */
  forNode?(nodeId: string): BrowserSessionsService
  /** 元信息变了（网页、内核、下载）就通知。帧和短暂事件不走这里。 */
  subscribe(listener: () => void): () => void
  nodes(): readonly BrowserNode[]
  kernel(nodeId: string): BrowserKernel
  /** 再试一次准备内核（下载失败、缺库装好之后）。 */
  prepareKernel(nodeId: string): void
  cancelKernelDownload(nodeId: string): void
  /** 没变时每次给同一个对象。 */
  get(pageId: string): BrowserPage | undefined
  open(conversationId: string, options?: BrowserOpenOptions): BrowserPage
  close(pageId: string): void
  /** url 是完整网址（搜索词由界面先换成搜索网址）。 */
  navigate(pageId: string, url: string): void
  back(pageId: string): void
  forward(pageId: string): void
  reload(pageId: string): void
  stop(pageId: string): void
  setZoom(pageId: string, zoom: number): void
  /** 换到另一台机器上打开同一个网址（原来那个网页关掉）。 */
  moveToNode(pageId: string, nodeId: string): void
  /** 视口大小（CSS 像素）与设备像素比：画面按它出，字才锐利。 */
  setViewport(pageId: string, viewport: { width: number; height: number; dpr: number }): void
  /** 这个网页在不在屏幕上：不在就停掉投送（省带宽），回来再接上。 */
  setVisible(pageId: string, visible: boolean): void
  /** 订阅画面；订上时先给最新的一帧。 */
  onFrame(pageId: string, listener: (frame: BrowserFrame) => void): () => void
  onPageEvent(pageId: string, listener: (event: BrowserPageEvent) => void): () => void
  input(pageId: string, input: BrowserInput): void
  inspectPoint(pageId: string, x: number, y: number): Promise<BrowserPointInfo>
  /** 回应对话框 / 权限 / 下拉框 / 日期时间 / 颜色 / 选文件（accept=false 是取消、拒绝）。 */
  answerPopup(pageId: string, popupId: string, answer: BrowserPopupAnswer): void
  /** 读取某个标签页实测的画面传输速率、帧率、丢帧率与往返延迟。 */
  transportStats(pageId: string): BrowserTransportStats
  find(pageId: string, query: string, options?: { backwards?: boolean }): void
  stopFind(pageId: string): void
  copySelection(pageId: string): Promise<string>
  /** agent 接管着的时候你临时自己来 / 交还给 agent（agent 在等，不收信）。 */
  takeOver(pageId: string): void
  handBack(pageId: string): void
  /** 取消 agent 接管：这个网页不再归 agent，之后能关；agent 收到一封信说它被收回了。 */
  release(pageId: string): void
  /** 浏览数据的共享：不给会话 = 所有会话的（设置页列表用）。 */
  shares(conversationId?: string, nodeId?: string): readonly BrowserShare[]
  /** 你主动把某个网站的登录状态共享给这个会话的 agent。 */
  share(conversationId: string, site: string, nodeId?: string): void
  revokeShare(shareId: string, nodeId?: string): void
  settings(nodeId?: string): BrowserSettings
  updateSettings(patch: Partial<BrowserSettings>, nodeId?: string): void
  downloads(conversationId: string): readonly BrowserDownload[]
  cancelDownload(id: string): void
  suggestions(conversationId: string, text: string, nodeId?: string): readonly BrowserSuggestion[]
}

declare module "cordis" {
  interface Context {
    browserSessions: BrowserSessionsService
  }
  interface Events {
    /**
     * 一个网页被开出来了（agent 开的，或网页里 target=_blank / window.open 开的）：界面给它开一个标签。
     * restore = 这个窗口刚连上时补开已经开着的网页（新开的窗口、刷新）：只补标签，不激活、不展开右侧栏。
     */
    "browser/page-opened"(page: BrowserPage, options: { activate: boolean; restore?: boolean }): void
    /**
     * 一个网页被后端关掉了（agent 调用 vantaloom_browser_close、网页 JS window.close()、或快照对账发现已销毁）：
     * 界面同步关掉所有指向它的浏览器侧边标签（含当前不活跃会话组里的标签），绝不退化成空白起始页。
     */
    "browser/page-closed"(pageId: string, page?: BrowserPage): void
  }
}

// 服务按 ctx 记住一份、subscribe 包一次（Cordis 每次取服务都是新代理，见 workspace-files/api.ts 同名说明）。
export function useBrowserSessions(): BrowserSessionsService {
  const ctx = useWorkbench()
  const plugins = useManagedPlugins()
  return React.useMemo(() => ctx.browserSessions, [ctx, plugins])
}

/** 订阅服务，返回 select 的结果（select 要么返回服务给的同一个对象，要么返回原始值，别每次新建）。 */
export function useBrowserValue<T>(select: (service: BrowserSessionsService) => T): T {
  const service = useBrowserSessions()
  const subscribe = React.useCallback((listener: () => void) => service.subscribe(listener), [service])
  const get = React.useCallback(() => select(service), [select, service])
  return React.useSyncExternalStore(subscribe, get, get)
}

export function useBrowserSettings(nodeId?: string): BrowserSettings {
  return useBrowserValue(
    React.useCallback((service: BrowserSessionsService) => service.settings(nodeId), [nodeId])
  )
}

export function useSearchEngine(nodeId?: string): SearchEngine {
  return currentSearchEngine(useBrowserSettings(nodeId))
}

/** 这个会话共享了这个网址所在网站的登录状态吗（隔离的网页才看；你的网页本来就是你的登录状态）。 */
const NO_SHARES: readonly BrowserShare[] = []

export function useShareFor(
  page: (Pick<BrowserPage, "conversationId" | "url" | "profile"> & { nodeId?: string }) | undefined
): BrowserShare | undefined {
  const conversationId = page?.conversationId
  const nodeId = page?.nodeId
  const shares = useBrowserValue(
    React.useCallback(
      (service: BrowserSessionsService) => (conversationId ? service.shares(conversationId, nodeId) : NO_SHARES),
      [conversationId, nodeId]
    )
  )
  if (!page || page.profile !== "isolated" || !page.url) return undefined
  const site = siteOf(page.url)
  return shares.find((share) => share.site === site)
}

export function useBrowserPage(pageId: string | undefined): BrowserPage | undefined {
  return useBrowserValue(React.useCallback((service) => (pageId ? service.get(pageId) : undefined), [pageId]))
}
