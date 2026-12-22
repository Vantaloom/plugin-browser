import { BrowserService as BrowserRpcService, GetBrowserSnapshotRequestSchema } from "@vantaloom/contracts"
import { toast } from "@vantaloom/ui/components/sonner"
import { type Context, Service } from "@vantaloom/workbench-kernel"

import type { Machine } from "@vantaloom/plugin-sdk/plugins/shell/api"

import {
  BROWSER_SESSIONS_SERVICE,
  type BrowserDownload,
  type BrowserFrame,
  type BrowserInput,
  type BrowserKernel,
  type BrowserNode,
  type BrowserOpenOptions,
  type BrowserPage,
  type BrowserPageEvent,
  type BrowserPointInfo,
  type BrowserPopupAnswer,
  type BrowserSessionsService,
  type BrowserSettings,
  type BrowserShare,
  type BrowserSuggestion,
  type BrowserTransportStats,
} from "../api"
import { BrowserFrameDecoder } from "./frame-decoder"
import { BrowserFrameTelemetry } from "./frame-telemetry"
import { BrowserLeaseShareSettingsClient } from "./lease-share-settings-client"
import { BrowserNodeEventStreams, type BrowserStreamEvent } from "./node-event-streams"
import { BrowserPageInteractionClient } from "./page-interaction-client"
import { BrowserPageNavigationClient } from "./page-navigation-client"
import {
  type AgentNotifier,
  type BrowserRpcClient,
  type LivePageRecord,
  LOCAL_NODE,
  OFFLINE_KERNEL,
  UNKNOWN_KERNEL,
} from "./proto-mappers"
import { createScopedBrowserSessionsView } from "./scoped-sessions-view"
import { BrowserStreamEventDispatcher } from "./stream-event-dispatcher"

export class BrowserSessionsServiceImpl extends Service implements BrowserSessionsService {
  static provide = BROWSER_SESSIONS_SERVICE

  private readonly subscriberId = `web-brw-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 7)}`
  private readonly listeners = new Set<() => void>()
  private readonly records = new Map<string, LivePageRecord>()
  private readonly kernels = new Map<string, BrowserKernel>()
  private readonly scopedViews = new Map<string, BrowserSessionsService>()

  private nodeCache: { from: readonly Machine[] | undefined; list: readonly BrowserNode[] } = {
    from: undefined,
    list: [LOCAL_NODE],
  }
  private syncedKey: string | null = null

  private readonly streams: BrowserNodeEventStreams
  private readonly telemetry = new BrowserFrameTelemetry()
  private readonly frameDecoder: BrowserFrameDecoder
  private readonly navClient: BrowserPageNavigationClient
  private readonly interactionClient: BrowserPageInteractionClient
  private readonly stateClient: BrowserLeaseShareSettingsClient
  private readonly dispatcher: BrowserStreamEventDispatcher

  constructor(ctx: Context, notify: AgentNotifier = () => {}) {
    super(ctx, BROWSER_SESSIONS_SERVICE)
    const normalizeNodeId = (id?: string | null) => this.normalizeNode(id)

    this.frameDecoder = new BrowserFrameDecoder({
      records: this.records,
      rpc: () => this.rpc(),
      normalizeNodeId,
      telemetry: this.telemetry,
    })

    this.streams = new BrowserNodeEventStreams({
      subscriberId: this.subscriberId,
      isConnected: () => this.isLiveV3(),
      nodes: () => this.nodes(),
      rpc: () => this.rpc(),
      normalizeNodeId,
      onEvent: (nodeId, ev) => this.handleStreamEvent(nodeId, ev),
    })

    this.stateClient = new BrowserLeaseShareSettingsClient({
      isConnected: () => this.isLiveV3(),
      records: this.records,
      kernels: this.kernels,
      rpc: () => this.rpc(),
      normalizeNodeId,
      ensureNodeStream: (nodeId) => this.streams.ensureNodeStream(nodeId),
      conversationNodeId: (convId) => this.conversationNodeId(convId),
      upsertPageFromServer: (page, rev, shouldEmit, rawServerId) =>
        this.dispatcher.upsertPageFromServer(page, rev, shouldEmit, rawServerId),
      toastError: (msg) => {
        toast.error(msg)
      },
      emit: () => this.emit(),
    })

    this.dispatcher = new BrowserStreamEventDispatcher({
      records: this.records,
      kernels: this.kernels,
      frameDecoder: this.frameDecoder,
      telemetry: this.telemetry,
      stateClient: this.stateClient,
      normalizeNodeId,
      emit: () => this.emit(),
      onPageOpened: (page, options) => this.ctx.emit("browser/page-opened", page, options),
      onPageClosed: (pageId, page) => this.ctx.emit("browser/page-closed", pageId, page),
      notify,
    })

    this.navClient = new BrowserPageNavigationClient({
      isConnected: () => this.isLiveV3(),
      records: this.records,
      rpc: () => this.rpc(),
      normalizeNodeId,
      ensureNodeStream: (nodeId) => this.streams.ensureNodeStream(nodeId),
      conversationNodeId: (convId) => this.conversationNodeId(convId),
      upsertPageFromServer: (page, rev, shouldEmit, rawServerId) =>
        this.dispatcher.upsertPageFromServer(page, rev, shouldEmit, rawServerId),
      disposeBitmap: (rec) => this.frameDecoder.disposeRecordBitmap(rec),
      toastError: (msg) => {
        toast.error(msg)
      },
      emit: () => this.emit(),
    })

    this.interactionClient = new BrowserPageInteractionClient({
      isConnected: () => this.isLiveV3(),
      records: this.records,
      rpc: () => this.rpc(),
      normalizeNodeId,
      toastError: (msg) => {
        toast.error(msg)
      },
      emit: () => this.emit(),
    })

    const syncNodeStreams = () => {
      if (!this.isLiveV3()) return
      const onlineIds = new Set<string>(["local"])
      for (const n of this.nodes()) {
        if (n.online) {
          onlineIds.add(n.id)
          this.streams.ensureNodeStream(n.id)
        } else if (n.id !== "local") {
          this.streams.stopNodeStream(n.id)
        }
      }
      for (const activeId of this.streams.activeNodeIds()) {
        if (activeId !== "local" && !onlineIds.has(activeId)) {
          this.streams.stopNodeStream(activeId)
        }
      }
    }

    const syncConn = () => {
      const conn = this.ctx.backend.getConnectionSnapshot()
      if (!conn.connected || conn.wireMode !== "connect-v1") {
        if (this.syncedKey !== null) {
          this.syncedKey = null
          this.streams.stopAllNodeStreams()
          this.stateClient.resetPullState()
          this.emit()
        }
        return
      }
      const key = `${conn.bootId ?? "v3"}:${conn.lastConnectedAtMs ?? 0}`
      if (this.syncedKey === key) return
      if (this.syncedKey !== null) {
        this.streams.stopAllNodeStreams()
      }
      this.syncedKey = key
      this.stateClient.resetPullState()
      syncNodeStreams()
    }

    const unsubConn = this.ctx.backend.subscribeConnection(syncConn)
    syncConn()

    const unsubMachines = this.ctx.machines.subscribe(() => {
      syncNodeStreams()
      this.emit()
    })

    this.ctx.on?.("backend/account-switched", () => {
      this.syncedKey = null
      this.streams.stopAllNodeStreams()
      this.frameDecoder.disposeAllBitmaps()
      this.records.clear()
      this.kernels.clear()
      this.scopedViews.clear()
      this.telemetry.clear()
      this.stateClient.clearAllAccountState()
      this.nodeCache = { from: undefined, list: [LOCAL_NODE] }
      this.emit()
      syncConn()
    })

    this.ctx.effect(
      () => () => {
        unsubConn()
        unsubMachines()
        this.scopedViews.clear()
        this.streams.stopAllNodeStreams()
        this.frameDecoder.disposeAllBitmaps()
        this.telemetry.clear()
      },
      "browserSessions.live"
    )
  }

  private normalizeNode(nodeId?: string | null): string {
    return this.ctx.backend?.normalizeNodeId
      ? this.ctx.backend.normalizeNodeId(nodeId)
      : (nodeId?.trim() || "local")
  }

  private isLiveV3(): boolean {
    const conn = this.ctx.backend.getConnectionSnapshot()
    return conn.connected && conn.wireMode === "connect-v1"
  }

  private rpc(): BrowserRpcClient {
    return this.ctx.backend.transport.client(BrowserRpcService)
  }

  private conversationNodeId(conversationId: string): string {
    if (!conversationId) return "local"
    try {
      const raw =
        this.ctx.conversations?.list?.().find((c) => c.id === conversationId)?.machine ??
        this.ctx.conversations?.get?.(conversationId)?.record?.machine
      return this.normalizeNode(raw)
    } catch {
      return "local"
    }
  }

  forNode = (nodeId: string): BrowserSessionsService => {
    const clean = this.normalizeNode(nodeId)
    if (clean === "local") return this
    let view = this.scopedViews.get(clean)
    if (!view) {
      view = createScopedBrowserSessionsView(this, clean)
      this.scopedViews.set(clean, view)
    }
    return view
  }

  subscribe = (listener: () => void): (() => void) => {
    this.listeners.add(listener)
    return () => this.listeners.delete(listener)
  }

  private emit(): void {
    this.stateClient.invalidateViewCaches()
    for (const fn of [...this.listeners]) fn()
  }

  handleStreamEvent(rawNodeId: string, ev: BrowserStreamEvent): void {
    this.dispatcher.handleStreamEvent(rawNodeId, ev)
  }

  nodes = (): readonly BrowserNode[] => {
    const machines = this.ctx.machines.list()
    if (machines !== this.nodeCache.from) {
      this.nodeCache = {
        from: machines,
        list: [
          LOCAL_NODE,
          ...machines
            .filter((m) => !m.isSelf)
            .map((m) => ({ id: this.normalizeNode(m.id), name: m.name, local: false, online: m.online })),
        ],
      }
    }
    return this.nodeCache.list
  }

  kernel = (nodeId: string): BrowserKernel => {
    if (!this.isLiveV3()) return OFFLINE_KERNEL
    const target = this.normalizeNode(nodeId)
    const nodeObj = this.nodes().find((n) => n.id === target)
    if (nodeObj && !nodeObj.online) return OFFLINE_KERNEL
    const known = this.kernels.get(target)
    if (known) return known
    if (!nodeObj || nodeObj.online) this.streams.ensureNodeStream(target)
    return UNKNOWN_KERNEL
  }

  prepareKernel = (nodeId: string): void => this.stateClient.prepareKernel(nodeId)
  cancelKernelDownload = (nodeId: string): void => this.stateClient.cancelKernelDownload(nodeId)

  get = (pageId: string): BrowserPage | undefined => this.records.get(pageId)?.page
  open = (conversationId: string, options?: BrowserOpenOptions): BrowserPage =>
    this.navClient.open(conversationId, options)
  close = (pageId: string): void => {
    this.telemetry.forgetPage(pageId)
    this.navClient.close(pageId)
  }
  navigate = (pageId: string, url: string): void => this.navClient.navigate(pageId, url)
  back = (pageId: string): void => this.navClient.back(pageId)
  forward = (pageId: string): void => this.navClient.forward(pageId)
  reload = (pageId: string): void => this.navClient.reload(pageId)
  stop = (pageId: string): void => this.navClient.stop(pageId)
  setZoom = (pageId: string, zoom: number): void => this.navClient.setZoom(pageId, zoom)
  moveToNode = (pageId: string, targetNodeId: string): void => this.navClient.moveToNode(pageId, targetNodeId)
  setViewport = (pageId: string, viewport: { width: number; height: number; dpr: number }): void =>
    this.navClient.setViewport(pageId, viewport)
  setVisible = (pageId: string, visible: boolean): void => this.navClient.setVisible(pageId, visible)

  onFrame = (pageId: string, listener: (frame: BrowserFrame) => void): (() => void) => {
    const rec = this.records.get(pageId)
    if (!rec) return () => {}
    rec.frameListeners.add(listener)
    if (rec.frame) listener(rec.frame)
    return () => rec.frameListeners.delete(listener)
  }

  onPageEvent = (pageId: string, listener: (event: BrowserPageEvent) => void): (() => void) => {
    const rec = this.records.get(pageId)
    if (!rec) return () => {}
    rec.eventListeners.add(listener)
    return () => rec.eventListeners.delete(listener)
  }

  input = (pageId: string, input: BrowserInput): void => this.interactionClient.input(pageId, input)
  inspectPoint = (pageId: string, x: number, y: number): Promise<BrowserPointInfo> =>
    this.interactionClient.inspectPoint(pageId, x, y)
  copySelection = (pageId: string): Promise<string> => this.interactionClient.copySelection(pageId)
  answerPopup = (pageId: string, popupId: string, answer: BrowserPopupAnswer): void =>
    this.interactionClient.answerPopup(pageId, popupId, answer)
  transportStats = (pageId: string): BrowserTransportStats => this.telemetry.snapshot(pageId)
  find = (pageId: string, query: string, options?: { backwards?: boolean }): void =>
    this.interactionClient.find(pageId, query, options)
  stopFind = (pageId: string): void => this.interactionClient.stopFind(pageId)

  takeOver = (pageId: string): void => this.stateClient.takeOver(pageId)
  handBack = (pageId: string): void => this.stateClient.handBack(pageId)
  release = (pageId: string): void => this.stateClient.release(pageId)
  shares = (conversationId?: string, nodeId?: string): readonly BrowserShare[] =>
    this.stateClient.shares(conversationId, nodeId)
  share = (conversationId: string, site: string, nodeId?: string): void =>
    this.stateClient.share(conversationId, site, nodeId)
  revokeShare = (shareId: string, nodeId?: string): void => this.stateClient.revokeShare(shareId, nodeId)
  settings = (nodeId?: string): BrowserSettings => this.stateClient.settings(nodeId)
  updateSettings = (patch: Partial<BrowserSettings>, nodeId?: string): void =>
    this.stateClient.updateSettings(patch, nodeId)
  downloads = (conversationId: string): readonly BrowserDownload[] => this.stateClient.downloads(conversationId)
  cancelDownload = (id: string): void => this.stateClient.cancelDownload(id)
  suggestions = (conversationId: string, text: string, nodeId?: string): readonly BrowserSuggestion[] =>
    this.stateClient.suggestions(conversationId, text, nodeId)
}

export { GetBrowserSnapshotRequestSchema }
