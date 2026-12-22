import { create } from "@bufbuild/protobuf"
import {
  BrowserLeaseOp,
  type BrowserHistoryEntry,
  type BrowserShareInfo,
  CancelBrowserDownloadRequestSchema,
  CancelBrowserKernelDownloadRequestSchema,
  GrantBrowserShareRequestSchema,
  PrepareBrowserKernelRequestSchema,
  QosTier,
  RevokeBrowserShareRequestSchema,
  UpdateBrowserLeaseRequestSchema,
} from "@vantaloom/contracts"

import { t } from "@vantaloom/plugin-sdk/shared/i18n"

import type {
  BrowserDownload,
  BrowserKernel,
  BrowserPage,
  BrowserSettings,
  BrowserShare,
  BrowserSuggestion,
} from "../api"
import { NS } from "../i18n"
import { siteOf } from "../url-helpers"
import {
  type BrowserRpcClient,
  type LivePageRecord,
  makeCmdMeta,
  mapKernel,
  mapPageInfo,
  mapSettings,
  mapShare,
  nodeHeaders,
  qualifyFrontendPageId,
  serverPageIdOf,
} from "./proto-mappers"
import { BrowserSettingsHistoryStore } from "./settings-history-store"

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export interface LeaseShareSettingsDeps {
  isConnected: () => boolean
  records: Map<string, LivePageRecord>
  kernels?: Map<string, BrowserKernel>
  rpc: () => BrowserRpcClient
  normalizeNodeId?: (nodeId?: string | null) => string
  ensureNodeStream?: (nodeId: string) => void
  conversationNodeId: (conversationId: string) => string
  upsertPageFromServer: (
    page: BrowserPage,
    revision: bigint,
    shouldEmit: boolean,
    rawServerPageId?: string
  ) => LivePageRecord
  toastError: (message: string) => void
  emit: () => void
}

export class BrowserLeaseShareSettingsClient {
  private readonly deps: LeaseShareSettingsDeps
  private readonly settingsHistory: BrowserSettingsHistoryStore

  private readonly downloadMap = new Map<string, BrowserDownload>()
  private readonly downloadServerIdById = new Map<string, string>()
  private readonly downloadOrder: string[] = []
  private readonly downloadCache = new Map<string, readonly BrowserDownload[]>()

  private readonly sharesByNode = new Map<string, readonly BrowserShare[]>()
  private readonly shareNodeById = new Map<string, string>()
  private readonly shareServerIdById = new Map<string, string>()
  private readonly shareCache = new Map<string, readonly BrowserShare[]>()

  constructor(deps: LeaseShareSettingsDeps) {
    this.deps = deps
    this.settingsHistory = new BrowserSettingsHistoryStore({
      isConnected: deps.isConnected,
      records: deps.records,
      kernels: deps.kernels,
      rpc: deps.rpc,
      normalizeNodeId: deps.normalizeNodeId,
      ensureNodeStream: deps.ensureNodeStream,
      conversationNodeId: deps.conversationNodeId,
      onSnapshotShares: (nodeId, shares) => {
        if (shares.length > 0 && !this.sharesByNode.has(nodeId)) {
          this.applyNodeShares(nodeId, shares as readonly BrowserShareInfo[])
        }
      },
      toastError: deps.toastError,
      emit: deps.emit,
    })
  }

  private normalizeNode(nodeId?: string | null): string {
    return this.deps.normalizeNodeId ? this.deps.normalizeNodeId(nodeId) : (nodeId?.trim() || "local")
  }

  invalidateViewCaches(): void {
    this.downloadCache.clear()
    this.shareCache.clear()
    this.settingsHistory.invalidateCaches()
  }

  resetPullState(): void {
    this.settingsHistory.resetPullState()
  }

  clearAllAccountState(): void {
    this.downloadMap.clear()
    this.downloadServerIdById.clear()
    this.downloadOrder.length = 0
    this.downloadCache.clear()
    this.sharesByNode.clear()
    this.shareNodeById.clear()
    this.shareServerIdById.clear()
    this.shareCache.clear()
    this.settingsHistory.clearAllAccountState()
  }

  prepareKernel(nodeId: string): void {
    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return
    }
    const target = this.normalizeNode(nodeId)
    this.deps.ensureNodeStream?.(target)
    void this.deps
      .rpc()
      .prepareBrowserKernel(
        create(PrepareBrowserKernelRequestSchema, {
          meta: makeCmdMeta(QosTier.P1_CONTROL, target),
        }),
        { headers: nodeHeaders(target) }
      )
      .then((res) => {
        if (res.kernel) {
          this.deps.kernels?.set(target, mapKernel(res.kernel))
          this.deps.emit()
        }
      })
      .catch((err: unknown) => {
        const message = err instanceof Error ? err.message : t(NS, "error.kernelStartFailed")
        this.deps.kernels?.set(target, { state: "failed", message })
        this.deps.emit()
        this.deps.toastError(t(NS, "error.prepareKernel", { message }))
      })
  }

  cancelKernelDownload(nodeId: string): void {
    if (!this.deps.isConnected()) return
    const target = this.normalizeNode(nodeId)
    void this.deps
      .rpc()
      .cancelBrowserKernelDownload(
        create(CancelBrowserKernelDownloadRequestSchema, {
          meta: makeCmdMeta(QosTier.P0_INTERACTIVE, target),
        }),
        { headers: nodeHeaders(target) }
      )
      .catch(() => {})
  }

  upsertDownload(dl: BrowserDownload): void {
    const cleanNode = this.normalizeNode(dl.nodeId)
    const rawId = dl.id
    const qualifiedId = qualifyFrontendPageId(cleanNode, rawId)
    const qualifiedPageId = qualifyFrontendPageId(cleanNode, dl.pageId)
    const normalized: BrowserDownload = { ...dl, id: qualifiedId, pageId: qualifiedPageId, nodeId: cleanNode }
    this.downloadServerIdById.set(qualifiedId, rawId)
    if (!this.downloadMap.has(qualifiedId)) this.downloadOrder.unshift(qualifiedId)
    this.downloadMap.set(qualifiedId, normalized)
  }

  applyNodeShares(nodeId: string, rawShares: readonly BrowserShareInfo[]): void {
    const cleanNode = this.normalizeNode(nodeId)
    for (const prev of this.sharesByNode.get(cleanNode) ?? []) {
      this.shareNodeById.delete(prev.id)
      this.shareServerIdById.delete(prev.id)
    }
    const mapped = rawShares.map((raw) => {
      const s = mapShare(raw)
      const qualifiedId = qualifyFrontendPageId(cleanNode, s.id)
      this.shareServerIdById.set(qualifiedId, s.id)
      this.shareNodeById.set(qualifiedId, cleanNode)
      return qualifiedId === s.id ? s : { ...s, id: qualifiedId }
    })
    this.sharesByNode.set(cleanNode, mapped)
    this.shareCache.clear()
  }

  applyServerSettings(nodeIdOrSettings: string | Parameters<typeof mapSettings>[0], st?: Parameters<typeof mapSettings>[0]): void {
    if (typeof nodeIdOrSettings === "string") this.settingsHistory.applyServerSettings(nodeIdOrSettings, st)
    else this.settingsHistory.applyServerSettings("local", nodeIdOrSettings)
  }

  mergeHistory(nodeIdOrEntries: string | readonly BrowserHistoryEntry[], entries?: readonly BrowserHistoryEntry[]): void {
    if (typeof nodeIdOrEntries === "string") this.settingsHistory.mergeHistory(nodeIdOrEntries, entries ?? [])
    else this.settingsHistory.mergeHistory("local", nodeIdOrEntries)
  }

  private resolveTargetNodeForShare(conversationId: string, site?: string): string {
    let fallbackPageNode: string | undefined
    for (const rec of this.deps.records.values()) {
      const p = rec.page
      if (p.conversationId !== conversationId) continue
      if (site && p.url && siteOf(p.url) === site) return this.normalizeNode(p.nodeId)
      if (p.profile === "isolated" || !fallbackPageNode) fallbackPageNode = this.normalizeNode(p.nodeId)
    }
    return fallbackPageNode ?? this.normalizeNode(this.deps.conversationNodeId(conversationId))
  }

  private allShares(nodeId?: string): BrowserShare[] {
    if (nodeId) {
      const clean = this.normalizeNode(nodeId)
      this.deps.ensureNodeStream?.(clean)
      return [...(this.sharesByNode.get(clean) ?? [])]
    }
    const out: BrowserShare[] = []
    for (const list of this.sharesByNode.values()) out.push(...list)
    return out
  }

  private mutateLease(
    pageId: string,
    op: BrowserLeaseOp,
    guard: (page: BrowserPage) => boolean,
    optimisticPatch: Partial<BrowserPage>
  ): void {
    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return
    }
    const rec = this.deps.records.get(pageId)
    if (!rec || !guard(rec.page)) return
    const prevPage = rec.page
    const nodeId = this.normalizeNode(rec.page.nodeId)
    const serverPageId = serverPageIdOf(rec, pageId)
    rec.page = { ...rec.page, ...optimisticPatch }
    this.deps.emit()

    void this.deps
      .rpc()
      .updateBrowserLease(
        create(UpdateBrowserLeaseRequestSchema, {
          meta: makeCmdMeta(QosTier.P0_INTERACTIVE, nodeId),
          pageId: serverPageId,
          op,
        }),
        { headers: nodeHeaders(nodeId) }
      )
      .then((res) => {
        if (res.page && this.deps.records.get(pageId) === rec) {
          const mapped = { ...mapPageInfo(res.page, nodeId), id: pageId }
          this.deps.upsertPageFromServer(mapped, res.page.revision, true, res.page.id || serverPageId)
        }
      })
      .catch((err) => {
        if (this.deps.records.get(pageId) === rec) {
          rec.page = prevPage
          this.deps.emit()
        }
        this.deps.toastError(t(NS, "error.lease", { message: errorMessage(err) }))
      })
  }

  takeOver(pageId: string): void {
    this.mutateLease(pageId, BrowserLeaseOp.TAKE_OVER, (p) => p.control === "agent", { control: "human" })
  }

  handBack(pageId: string): void {
    this.mutateLease(pageId, BrowserLeaseOp.HAND_BACK, (p) => p.control === "human", { control: "agent" })
  }

  release(pageId: string): void {
    this.mutateLease(pageId, BrowserLeaseOp.RELEASE, (p) => p.control !== "idle", {
      control: "idle",
      agentName: undefined,
      agentBusy: false,
    })
  }

  shares(conversationId?: string, nodeId?: string): readonly BrowserShare[] {
    const cleanScope = nodeId ? this.normalizeNode(nodeId) : "*"
    const key = `${cleanScope}\u0000${conversationId ?? "*"}`
    const cached = this.shareCache.get(key)
    if (cached) return cached
    const all = this.allShares(nodeId)
    const list = conversationId ? all.filter((s) => s.conversationId === conversationId) : all
    this.shareCache.set(key, list)
    return list
  }

  share(conversationId: string, site: string, nodeId?: string): void {
    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return
    }
    if (!conversationId || !site) return
    const targetNode = nodeId
      ? this.normalizeNode(nodeId)
      : this.resolveTargetNodeForShare(conversationId, site)
    this.deps.ensureNodeStream?.(targetNode)

    void this.deps
      .rpc()
      .grantBrowserShare(
        create(GrantBrowserShareRequestSchema, {
          meta: makeCmdMeta(QosTier.P1_CONTROL, targetNode),
          conversationId,
          site,
          via: "user",
        }),
        { headers: nodeHeaders(targetNode) }
      )
      .then((res) => {
        this.applyNodeShares(targetNode, res.shares)
        this.deps.emit()
      })
      .catch((err) => {
        this.deps.toastError(t(NS, "error.share", { message: errorMessage(err) }))
      })
  }

  private resolveShareForRevoke(
    shareId: string,
    nodeId?: string
  ): { targetNode: string; frontendShareId: string; serverShareId: string; existingShare?: BrowserShare } {
    if (nodeId) {
      const cleanNode = this.normalizeNode(nodeId)
      const hit = (this.sharesByNode.get(cleanNode) ?? []).find(
        (s) => s.id === shareId || this.shareServerIdById.get(s.id) === shareId
      )
      if (hit) {
        return {
          targetNode: cleanNode,
          frontendShareId: hit.id,
          serverShareId: this.shareServerIdById.get(hit.id) ?? shareId,
          existingShare: hit,
        }
      }
      const prefix = `${cleanNode}:`
      const rawId = cleanNode !== "local" && shareId.startsWith(prefix) ? shareId.slice(prefix.length) : shareId
      return {
        targetNode: cleanNode,
        frontendShareId: qualifyFrontendPageId(cleanNode, rawId),
        serverShareId: rawId,
      }
    }
    const directNode = this.shareNodeById.get(shareId)
    if (directNode) {
      const existingShare = (this.sharesByNode.get(directNode) ?? []).find((s) => s.id === shareId)
      return {
        targetNode: directNode,
        frontendShareId: shareId,
        serverShareId: this.shareServerIdById.get(shareId) ?? shareId,
        existingShare,
      }
    }
    for (const [candidateNode, list] of this.sharesByNode.entries()) {
      const hit = list.find((s) => this.shareServerIdById.get(s.id) === shareId)
      if (hit) {
        return {
          targetNode: candidateNode,
          frontendShareId: hit.id,
          serverShareId: this.shareServerIdById.get(hit.id) ?? shareId,
          existingShare: hit,
        }
      }
    }
    return { targetNode: "local", frontendShareId: shareId, serverShareId: shareId }
  }

  revokeShare(shareId: string, nodeId?: string): void {
    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return
    }
    const { targetNode, frontendShareId, serverShareId, existingShare } = this.resolveShareForRevoke(
      shareId,
      nodeId
    )

    const prevNodeShares = this.sharesByNode.get(targetNode) ?? []
    this.sharesByNode.set(
      targetNode,
      prevNodeShares.filter((s) => s.id !== frontendShareId)
    )
    this.shareNodeById.delete(frontendShareId)
    this.shareServerIdById.delete(frontendShareId)
    this.shareCache.clear()
    this.deps.emit()

    void this.deps
      .rpc()
      .revokeBrowserShare(
        create(RevokeBrowserShareRequestSchema, {
          meta: makeCmdMeta(QosTier.P1_CONTROL, targetNode),
          shareId: serverShareId,
        }),
        { headers: nodeHeaders(targetNode) }
      )
      .then((res) => {
        this.applyNodeShares(targetNode, res.shares)
        this.deps.emit()
      })
      .catch((err) => {
        this.sharesByNode.set(targetNode, prevNodeShares)
        if (existingShare) {
          this.shareNodeById.set(frontendShareId, targetNode)
          this.shareServerIdById.set(frontendShareId, serverShareId)
        }
        this.shareCache.clear()
        this.deps.emit()
        this.deps.toastError(t(NS, "error.revokeShare", { message: errorMessage(err) }))
      })
  }

  settings(nodeId = "local"): BrowserSettings {
    return this.settingsHistory.settings(nodeId)
  }

  updateSettings(patch: Partial<BrowserSettings>, nodeId = "local"): void {
    this.settingsHistory.updateSettings(patch, nodeId)
  }

  downloads(conversationId: string): readonly BrowserDownload[] {
    const cached = this.downloadCache.get(conversationId)
    if (cached) return cached
    const list: BrowserDownload[] = []
    for (const id of this.downloadOrder) {
      const dl = this.downloadMap.get(id)
      if (dl && dl.conversationId === conversationId) list.push(dl)
    }
    this.downloadCache.set(conversationId, list)
    return list
  }

  cancelDownload(id: string): void {
    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return
    }
    const existing =
      this.downloadMap.get(id) ??
      [...this.downloadMap.values()].find((item) => this.downloadServerIdById.get(item.id) === id)
    const mapKey = existing?.id ?? id
    const nodeId = this.normalizeNode(existing?.nodeId)
    const serverDownloadId = this.downloadServerIdById.get(mapKey) ?? id
    if (existing && existing.state === "progress") {
      this.downloadMap.set(mapKey, { ...existing, state: "canceled" })
      this.downloadCache.delete(existing.conversationId)
      this.deps.emit()
    }

    void this.deps
      .rpc()
      .cancelBrowserDownload(
        create(CancelBrowserDownloadRequestSchema, {
          meta: makeCmdMeta(QosTier.P0_INTERACTIVE, nodeId),
          downloadId: serverDownloadId,
        }),
        { headers: nodeHeaders(nodeId) }
      )
      .catch((err) => {
        if (existing) {
          this.downloadMap.set(mapKey, existing)
          this.downloadCache.delete(existing.conversationId)
          this.deps.emit()
        }
        this.deps.toastError(t(NS, "error.cancelDownload", { message: errorMessage(err) }))
      })
  }

  suggestions(conversationId: string, text: string, nodeId?: string): readonly BrowserSuggestion[] {
    return this.settingsHistory.suggestions(conversationId, text, nodeId)
  }
}
