import { create } from "@bufbuild/protobuf"
import {
  BrowserNavigateOp,
  BrowserViewportSpecSchema,
  CloseBrowserPageRequestSchema,
  ConfigureBrowserPageRequestSchema,
  NavigateBrowserPageRequestSchema,
  OpenBrowserPageRequestSchema,
  QosTier,
} from "@vantaloom/contracts"

import { t } from "@vantaloom/plugin-sdk/shared/i18n"

import type { BrowserOpenOptions, BrowserPage, BrowserProfile } from "../api"
import { NS } from "../i18n"
import {
  type BrowserRpcClient,
  createInitialBrowserPage,
  createLivePageRecord,
  type LivePageRecord,
  makeCmdMeta,
  mapPageInfo,
  nodeHeaders,
  qualifyFrontendPageId,
  serverPageIdOf,
  toProtoProfile,
} from "./proto-mappers"

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export interface PageNavigationDeps {
  isConnected: () => boolean
  records: Map<string, LivePageRecord>
  rpc: () => BrowserRpcClient
  normalizeNodeId?: (nodeId?: string | null) => string
  ensureNodeStream: (nodeId: string) => void
  conversationNodeId?: (convId: string) => string
  upsertPageFromServer: (
    page: BrowserPage,
    revision: bigint,
    shouldEmit: boolean,
    rawServerPageId?: string
  ) => LivePageRecord
  disposeBitmap: (rec: LivePageRecord) => void
  toastError: (message: string) => void
  emit: () => void
}

export class BrowserPageNavigationClient {
  private readonly deps: PageNavigationDeps
  private counter = 0

  constructor(deps: PageNavigationDeps) {
    this.deps = deps
  }

  private normalizeNode(nodeId?: string | null): string {
    return this.deps.normalizeNodeId
      ? this.deps.normalizeNodeId(nodeId)
      : (nodeId?.trim() || "local")
  }

  open(conversationId: string, options: BrowserOpenOptions = {}): BrowserPage {
    const rawClientId = `page-${Date.now().toString(36)}-${++this.counter}`
    const openerRec = options.openerId ? this.deps.records.get(options.openerId) : undefined
    const opener = openerRec?.page
    const fallbackNode = conversationId ? (this.deps.conversationNodeId?.(conversationId) || "local") : "local"
    const nodeId = this.normalizeNode(options.nodeId || opener?.nodeId || fallbackNode)
    const id = qualifyFrontendPageId(nodeId, rawClientId)
    const serverOpenerId = options.openerId
      ? (openerRec ? serverPageIdOf(openerRec, options.openerId) : options.openerId)
      : ""
    const profile: BrowserProfile = opener?.profile ?? options.profile ?? "personal"
    const initUrl = options.url ?? ""

    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return createInitialBrowserPage({
        id,
        nodeId,
        conversationId,
        url: initUrl,
        profile,
        openerId: options.openerId,
        crashed: true,
      })
    }

    const page = createInitialBrowserPage({
      id,
      nodeId,
      conversationId,
      url: initUrl,
      profile,
      openerId: options.openerId,
      crashed: false,
    })
    const rec = createLivePageRecord(page, {
      serverPageId: rawClientId,
      serverRevision: 0n,
      createdRemote: false,
      tabAnnounced: true,
      pendingLocalNavUrl: initUrl || null,
      visible: true,
    })
    this.deps.records.set(id, rec)
    this.deps.emit()

    this.deps.ensureNodeStream(nodeId)
    rec.openReady = this.deps
      .rpc()
      .openBrowserPage(
        create(OpenBrowserPageRequestSchema, {
          meta: makeCmdMeta(QosTier.P1_CONTROL, nodeId),
          clientPageId: rawClientId,
          conversationId,
          url: initUrl,
          profile: toProtoProfile(profile),
          openerId: serverOpenerId,
          viewport: create(BrowserViewportSpecSchema, {
            width: Math.round(rec.viewport.width),
            height: Math.round(rec.viewport.height),
            dpr: rec.viewport.dpr,
          }),
          visible: rec.visible,
        }),
        { headers: nodeHeaders(nodeId) }
      )
      .then((res) => {
        const cur = this.deps.records.get(id)
        if (!cur) return
        cur.createdRemote = true
        if (res.page) {
          cur.serverPageId = res.page.id || rawClientId
          const mapped = { ...mapPageInfo(res.page, nodeId), id }
          this.deps.upsertPageFromServer(mapped, res.page.revision, true, cur.serverPageId)
        }
      })
      .catch((err: unknown) => {
        const cur = this.deps.records.get(id)
        if (cur) {
          cur.pendingLocalNavUrl = null
          cur.page = {
            ...cur.page,
            loading: false,
            progress: 0,
            crashed: true,
            crashReason: "browser",
          }
          this.deps.emit()
        }
        this.deps.toastError(t(NS, "error.openPage", { message: errorMessage(err) }))
      })

    return page
  }

  close(pageId: string): void {
    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return
    }
    const rec = this.deps.records.get(pageId)
    if (!rec || rec.page.control !== "idle") return
    const nodeId = this.normalizeNode(rec.page.nodeId)
    const serverPageId = serverPageIdOf(rec, pageId)
    this.deps.disposeBitmap(rec)
    this.deps.records.delete(pageId)
    this.deps.emit()

    void this.deps
      .rpc()
      .closeBrowserPage(
        create(CloseBrowserPageRequestSchema, {
          meta: makeCmdMeta(QosTier.P1_CONTROL, nodeId),
          pageId: serverPageId,
        }),
        { headers: nodeHeaders(nodeId) }
      )
      .catch(() => {})
  }

  navigate(pageId: string, url: string): void {
    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return
    }
    const rec = this.deps.records.get(pageId)
    if (!rec || !url) return
    const nodeId = this.normalizeNode(rec.page.nodeId)
    rec.pendingLocalNavUrl = url
    rec.page = {
      ...rec.page,
      url,
      loading: true,
      progress: 0.1,
      crashed: false,
      crashReason: undefined,
      popups: [],
    }
    this.deps.emit()

    this.deps.ensureNodeStream(nodeId)
    void rec.openReady.then(() => {
      if (this.deps.records.get(pageId) !== rec) return
      const serverPageId = serverPageIdOf(rec, pageId)
      return this.deps
        .rpc()
        .navigateBrowserPage(
          create(NavigateBrowserPageRequestSchema, {
            meta: makeCmdMeta(QosTier.P1_CONTROL, nodeId),
            pageId: serverPageId,
            op: BrowserNavigateOp.URL,
            url,
          }),
          { headers: nodeHeaders(nodeId) }
        )
        .then((res) => {
          if (res.page && this.deps.records.get(pageId) === rec) {
            const mapped = { ...mapPageInfo(res.page, nodeId), id: pageId }
            this.deps.upsertPageFromServer(mapped, res.page.revision, true, res.page.id || serverPageId)
          }
        })
        .catch((err: unknown) => {
          if (this.deps.records.get(pageId) === rec) {
            rec.pendingLocalNavUrl = null
            rec.page = {
              ...rec.page,
              loading: false,
              progress: 0,
              crashed: true,
              crashReason: "page",
            }
            this.deps.emit()
          }
          this.deps.toastError(t(NS, "error.navigate", { message: errorMessage(err) }))
        })
    })
  }

  private navOp(pageId: string, op: BrowserNavigateOp, qos = QosTier.P1_CONTROL, silent = false): void {
    if (!this.deps.isConnected()) return
    const rec = this.deps.records.get(pageId)
    if (!rec) return
    const nodeId = this.normalizeNode(rec.page.nodeId)
    const serverPageId = serverPageIdOf(rec, pageId)
    if (op === BrowserNavigateOp.STOP) {
      rec.page = { ...rec.page, loading: false, progress: 1 }
      this.deps.emit()
    }
    void this.deps
      .rpc()
      .navigateBrowserPage(
        create(NavigateBrowserPageRequestSchema, {
          meta: makeCmdMeta(qos, nodeId),
          pageId: serverPageId,
          op,
        }),
        { headers: nodeHeaders(nodeId) }
      )
      .catch((err) => {
        if (!silent) this.deps.toastError(t(NS, "error.navigate", { message: errorMessage(err) }))
      })
  }

  back(pageId: string): void {
    this.navOp(pageId, BrowserNavigateOp.BACK)
  }

  forward(pageId: string): void {
    this.navOp(pageId, BrowserNavigateOp.FORWARD)
  }

  reload(pageId: string): void {
    this.navOp(pageId, BrowserNavigateOp.RELOAD)
  }

  stop(pageId: string): void {
    this.navOp(pageId, BrowserNavigateOp.STOP, QosTier.P0_INTERACTIVE, true)
  }

  setZoom(pageId: string, zoom: number): void {
    if (!this.deps.isConnected()) return
    const rec = this.deps.records.get(pageId)
    if (!rec) return
    const prevZoom = rec.page.zoom
    const next = Math.min(3, Math.max(0.25, Math.round(zoom * 100) / 100))
    const nodeId = this.normalizeNode(rec.page.nodeId)
    const serverPageId = serverPageIdOf(rec, pageId)
    rec.page = { ...rec.page, zoom: next }
    this.deps.emit()

    void this.deps
      .rpc()
      .configureBrowserPage(
        create(ConfigureBrowserPageRequestSchema, {
          meta: makeCmdMeta(QosTier.P1_CONTROL, nodeId),
          pageId: serverPageId,
          hasZoom: true,
          zoom: next,
        }),
        { headers: nodeHeaders(nodeId) }
      )
      .catch(() => {
        if (this.deps.records.get(pageId) === rec) {
          rec.page = { ...rec.page, zoom: prevZoom }
          this.deps.emit()
        }
      })
  }

  /**
   * Moves `pageId` to `targetNodeId` safely:
   * opens the page on `nextNode` FIRST, and ONLY closes `oldNode` after `nextNode` succeeds.
   * On failure, rolls back `rec.page` to `oldNode` intact and surfaces `toast.error`.
   */
  moveToNode(pageId: string, targetNodeId: string): void {
    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return
    }
    const rec = this.deps.records.get(pageId)
    const nextNode = this.normalizeNode(targetNodeId)
    if (!rec) return
    const oldNode = this.normalizeNode(rec.page.nodeId)
    if (oldNode === nextNode) return

    const prevPage = rec.page
    const oldServerPageId = serverPageIdOf(rec, pageId)
    const prevRevision = rec.serverRevision
    const prevPendingNav = rec.pendingLocalNavUrl
    const currentUrl = prevPage.url
    const convId = prevPage.conversationId
    const prof = prevPage.profile

    rec.page = {
      ...prevPage,
      nodeId: nextNode,
      loading: Boolean(currentUrl),
      progress: currentUrl ? 0.1 : 0,
      crashed: false,
      crashReason: undefined,
    }
    this.deps.emit()

    this.deps.ensureNodeStream(nextNode)
    rec.openReady = this.deps
      .rpc()
      .openBrowserPage(
        create(OpenBrowserPageRequestSchema, {
          meta: makeCmdMeta(QosTier.P1_CONTROL, nextNode),
          clientPageId: oldServerPageId,
          conversationId: convId,
          url: currentUrl,
          profile: toProtoProfile(prof),
          viewport: create(BrowserViewportSpecSchema, {
            width: Math.round(rec.viewport.width),
            height: Math.round(rec.viewport.height),
            dpr: rec.viewport.dpr,
          }),
          visible: rec.visible,
        }),
        { headers: nodeHeaders(nextNode) }
      )
      .then((res) => {
        if (this.deps.records.get(pageId) !== rec) return
        this.deps.disposeBitmap(rec)
        rec.decodeSeq = 0n
        rec.serverRevision = 0n
        rec.createdRemote = true
        rec.pendingLocalNavUrl = currentUrl || null
        rec.serverPageId = res.page?.id || oldServerPageId
        if (res.page) {
          const mapped = { ...mapPageInfo(res.page, nextNode), id: pageId }
          this.deps.upsertPageFromServer(mapped, res.page.revision, true, rec.serverPageId)
        } else {
          rec.page = {
            ...rec.page,
            nodeId: nextNode,
            title: "",
            favicon: undefined,
            canGoBack: false,
            canGoForward: false,
            popups: [],
          }
          this.deps.emit()
        }

        // Only close oldNode AFTER nextNode successfully opened!
        void this.deps
          .rpc()
          .closeBrowserPage(
            create(CloseBrowserPageRequestSchema, {
              meta: makeCmdMeta(QosTier.P1_CONTROL, oldNode),
              pageId: oldServerPageId,
              force: true,
            }),
            { headers: nodeHeaders(oldNode) }
          )
          .catch(() => {})
      })
      .catch((err: unknown) => {
        if (this.deps.records.get(pageId) === rec) {
          rec.page = prevPage
          rec.serverPageId = oldServerPageId
          rec.serverRevision = prevRevision
          rec.pendingLocalNavUrl = prevPendingNav
          this.deps.emit()
        }
        this.deps.toastError(t(NS, "error.moveToNode", { message: errorMessage(err) }))
      })
  }

  setViewport(pageId: string, viewport: { width: number; height: number; dpr: number }): void {
    if (!this.deps.isConnected()) return
    const rec = this.deps.records.get(pageId)
    if (!rec) return
    const w = Math.max(64, Math.round(viewport.width))
    const h = Math.max(64, Math.round(viewport.height))
    const dpr = viewport.dpr > 0 ? viewport.dpr : 1
    rec.viewport = { width: w, height: h, dpr }

    void rec.openReady.then(() => {
      if (this.deps.records.get(pageId) !== rec) return
      const nodeId = this.normalizeNode(rec.page.nodeId)
      const serverPageId = serverPageIdOf(rec, pageId)
      return this.deps
        .rpc()
        .configureBrowserPage(
          create(ConfigureBrowserPageRequestSchema, {
            meta: makeCmdMeta(QosTier.P1_CONTROL, nodeId),
            pageId: serverPageId,
            hasViewport: true,
            viewport: create(BrowserViewportSpecSchema, {
              width: rec.viewport.width,
              height: rec.viewport.height,
              dpr: rec.viewport.dpr,
            }),
          }),
          { headers: nodeHeaders(nodeId) }
        )
        .then(() => {
          rec.viewportError = ""
        })
        .catch((err) => {
          const message = errorMessage(err)
          if (message === rec.viewportError) return
          rec.viewportError = message
          this.deps.toastError(t(NS, "error.viewport", { message }))
        })
    })
  }

  setVisible(pageId: string, visible: boolean): void {
    if (!this.deps.isConnected()) return
    const rec = this.deps.records.get(pageId)
    if (!rec || rec.visible === visible) return
    rec.visible = visible

    void rec.openReady.then(() => {
      if (this.deps.records.get(pageId) !== rec) return
      const nodeId = this.normalizeNode(rec.page.nodeId)
      const serverPageId = serverPageIdOf(rec, pageId)
      return this.deps
        .rpc()
        .configureBrowserPage(
          create(ConfigureBrowserPageRequestSchema, {
            meta: makeCmdMeta(QosTier.P1_CONTROL, nodeId),
            pageId: serverPageId,
            hasVisible: true,
            visible: rec.visible,
          }),
          { headers: nodeHeaders(nodeId) }
        )
        .catch(() => {})
    })
  }
}
