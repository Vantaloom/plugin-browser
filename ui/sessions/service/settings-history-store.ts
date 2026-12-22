import { create } from "@bufbuild/protobuf"
import {
  type BrowserHistoryEntry,
  GetBrowserSnapshotRequestSchema,
  QosTier,
  UpdateBrowserSettingsRequestSchema,
} from "@vantaloom/contracts"

import { t } from "@vantaloom/plugin-sdk/shared/i18n"

import type { BrowserKernel, BrowserPage, BrowserSettings, BrowserSuggestion } from "../api"
import { NS } from "../i18n"
import { BUILTIN_SEARCH_ENGINES } from "../url-helpers"
import {
  type BrowserRpcClient,
  DEFAULT_SETTINGS,
  type LivePageRecord,
  makeCmdMeta,
  makeTarget,
  mapKernel,
  mapSettings,
  nodeHeaders,
} from "./proto-mappers"

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

export interface BrowserSettingsHistoryDeps {
  isConnected: () => boolean
  records: Map<string, LivePageRecord>
  kernels?: Map<string, BrowserKernel>
  rpc: () => BrowserRpcClient
  normalizeNodeId?: (nodeId?: string | null) => string
  ensureNodeStream?: (nodeId: string) => void
  conversationNodeId: (conversationId: string) => string
  onSnapshotShares?: (nodeId: string, shares: Parameters<typeof Array.prototype.slice>[0] extends never ? never : readonly unknown[]) => void
  toastError: (message: string) => void
  emit: () => void
}

/**
 * Per-node browser settings and browsing history store across `"local"` and remote LoomNet nodes.
 * Ensures switching the Machine Bar in `BrowserSettingsPage` genuinely reads and mutates
 * the selected remote machine's `BrowserService` settings & history.
 */
export class BrowserSettingsHistoryStore {
  private readonly deps: BrowserSettingsHistoryDeps
  private readonly settingsByNode = new Map<string, BrowserSettings>()
  private readonly historyByNode = new Map<string, Array<{ url: string; title: string; favicon?: string }>>()
  private readonly suggestionCache = new Map<string, readonly BrowserSuggestion[]>()
  private readonly pullingNodes = new Set<string>()
  private readonly pulledNodes = new Set<string>()
  private accountEpoch = 0

  constructor(deps: BrowserSettingsHistoryDeps) {
    this.deps = deps
  }

  private normalizeNode(nodeId?: string | null): string {
    return this.deps.normalizeNodeId
      ? this.deps.normalizeNodeId(nodeId)
      : (nodeId?.trim() || "local")
  }

  invalidateCaches(): void {
    this.suggestionCache.clear()
  }

  resetPullState(): void {
    this.pullingNodes.clear()
    this.pulledNodes.clear()
  }

  clearAllAccountState(): void {
    this.accountEpoch++
    this.settingsByNode.clear()
    this.historyByNode.clear()
    this.suggestionCache.clear()
    this.pullingNodes.clear()
    this.pulledNodes.clear()
  }

  applyServerSettings(nodeId: string, st: Parameters<typeof mapSettings>[0]): void {
    const clean = this.normalizeNode(nodeId)
    this.pulledNodes.add(clean)
    this.settingsByNode.set(clean, mapSettings(st))
  }

  mergeHistory(nodeId: string, entries: readonly BrowserHistoryEntry[]): void {
    const clean = this.normalizeNode(nodeId)
    const prevList = this.historyByNode.get(clean) ?? []
    const seen = new Set<string>()
    const next: Array<{ url: string; title: string; favicon?: string }> = []
    for (const e of entries) {
      if (e.url && !seen.has(e.url)) {
        seen.add(e.url)
        next.push({ url: e.url, title: e.title || e.url, favicon: e.favicon || undefined })
      }
    }
    for (const old of prevList) {
      if (!seen.has(old.url)) {
        seen.add(old.url)
        next.push(old)
      }
      if (next.length >= 80) break
    }
    this.historyByNode.set(clean, next)
  }

  private ensureNodeLoaded(cleanNode: string): void {
    if (!this.deps.isConnected()) return
    this.deps.ensureNodeStream?.(cleanNode)
    if (this.pulledNodes.has(cleanNode) || this.pullingNodes.has(cleanNode)) return
    const client = this.deps.rpc()
    if (typeof client.getBrowserSnapshot !== "function") return
    const epoch = this.accountEpoch
    this.pullingNodes.add(cleanNode)
    void client
      .getBrowserSnapshot(
        create(GetBrowserSnapshotRequestSchema, {
          target: makeTarget(cleanNode, QosTier.P1_CONTROL),
        }),
        { headers: nodeHeaders(cleanNode) }
      )
      .then((snap) => {
        if (this.accountEpoch !== epoch) return
        this.pulledNodes.add(cleanNode)
        if (snap.kernel) this.deps.kernels?.set(cleanNode, mapKernel(snap.kernel))
        if (!this.settingsByNode.has(cleanNode) || snap.settings) {
          this.settingsByNode.set(cleanNode, mapSettings(snap.settings))
        }
        if (snap.history.length > 0) this.mergeHistory(cleanNode, snap.history)
        this.deps.onSnapshotShares?.(cleanNode, snap.shares)
        this.deps.emit()
      })
      .catch(() => {
        // Event stream or user retry will populate when node comes online
      })
      .finally(() => {
        this.pullingNodes.delete(cleanNode)
      })
  }

  settings(nodeId = "local"): BrowserSettings {
    const clean = this.normalizeNode(nodeId)
    if (!this.settingsByNode.has(clean)) {
      this.ensureNodeLoaded(clean)
    }
    return this.settingsByNode.get(clean) ?? DEFAULT_SETTINGS
  }

  updateSettings(patch: Partial<BrowserSettings>, nodeId = "local"): void {
    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return
    }
    const clean = this.normalizeNode(nodeId)
    const prevHad = this.settingsByNode.has(clean)
    const prevSettings = this.settingsByNode.get(clean) ?? DEFAULT_SETTINGS
    const next: BrowserSettings = { ...prevSettings, ...patch }
    const all = [...BUILTIN_SEARCH_ENGINES, ...next.customEngines]
    if (!all.some((e) => e.id === next.searchEngine)) next.searchEngine = "bing"
    this.settingsByNode.set(clean, next)
    this.pulledNodes.add(clean)
    this.deps.emit()

    void this.deps
      .rpc()
      .updateBrowserSettings(
        create(UpdateBrowserSettingsRequestSchema, {
          meta: makeCmdMeta(QosTier.P1_CONTROL, clean),
          searchEngine: next.searchEngine,
          customEngines: next.customEngines.map((e) => ({ id: e.id, name: e.name, url: e.url })),
        }),
        { headers: nodeHeaders(clean) }
      )
      .catch((err) => {
        if (prevHad) this.settingsByNode.set(clean, prevSettings)
        else this.settingsByNode.delete(clean)
        this.deps.emit()
        this.deps.toastError(t(NS, "error.updateSettings", { message: errorMessage(err) }))
      })
  }

  suggestions(conversationId: string, text: string, nodeId?: string): readonly BrowserSuggestion[] {
    const targetNode = this.normalizeNode(
      nodeId || (conversationId ? this.deps.conversationNodeId(conversationId) : "local")
    )
    const key = `${targetNode}\u0000${conversationId}\u0000${text}`
    const cached = this.suggestionCache.get(key)
    if (cached) return cached

    const query = text.trim().toLowerCase()
    const matches = (url: string, title: string) => !query || `${url} ${title}`.toLowerCase().includes(query)

    const openPages: BrowserSuggestion[] = [...this.deps.records.values()]
      .map((r) => r.page)
      .filter((p: BrowserPage) => p.conversationId === conversationId && p.url && query && matches(p.url, p.title))
      .map((p) => ({
        kind: "open-page",
        url: p.url,
        title: p.title,
        favicon: p.favicon,
        pageId: p.id,
      }))

    const historyList = this.historyByNode.get(targetNode) ?? this.historyByNode.get("local") ?? []
    const histItems: BrowserSuggestion[] = historyList
      .filter((h) => matches(h.url, h.title))
      .map((h) => ({
        kind: "history",
        url: h.url,
        title: h.title,
        favicon: h.favicon,
      }))

    const res = [...openPages, ...histItems].slice(0, query ? 6 : 8)
    this.suggestionCache.set(key, res)
    return res
  }
}
