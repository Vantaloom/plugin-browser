import { BrowserEventKind } from "@vantaloom/contracts"

import type { BrowserKernel, BrowserPage } from "../api"
import type { BrowserFrameDecoder } from "./frame-decoder"
import type { BrowserFrameTelemetry } from "./frame-telemetry"
import type { BrowserLeaseShareSettingsClient } from "./lease-share-settings-client"
import type { BrowserStreamEvent } from "./node-event-streams"
import {
  type AgentNotifier,
  findRecordByServerPageId,
  type LivePageRecord,
  mapDownload,
  mapEphemeralEvent,
  mapKernel,
  mapPageInfo,
  mapServerPageForNode,
  serverPageIdOf,
  upsertPageRecordFromServer,
} from "./proto-mappers"

export interface BrowserStreamEventDispatcherDeps {
  records: Map<string, LivePageRecord>
  kernels: Map<string, BrowserKernel>
  frameDecoder: BrowserFrameDecoder
  telemetry: BrowserFrameTelemetry
  stateClient: BrowserLeaseShareSettingsClient
  normalizeNodeId?: (nodeId?: string | null) => string
  emit: () => void
  onPageOpened: (page: BrowserPage, options: { activate: boolean; restore?: boolean }) => void
  onPageClosed: (pageId: string, page: BrowserPage) => void
  notify?: AgentNotifier
}

/**
 * Pure JSX-free stream event & server-page upsert dispatcher for `BrowserSessionsService`.
 * Normalizes incoming `nodeId`s and isolates cross-machine `(nodeId, serverPageId)` pages and frames.
 */
export class BrowserStreamEventDispatcher {
  private readonly deps: BrowserStreamEventDispatcherDeps

  constructor(deps: BrowserStreamEventDispatcherDeps) {
    this.deps = deps
  }

  private normalizeNode(nodeId?: string | null): string {
    return this.deps.normalizeNodeId
      ? this.deps.normalizeNodeId(nodeId)
      : (nodeId?.trim() || "local")
  }

  upsertPageFromServer(
    nextPage: BrowserPage,
    revision: bigint,
    shouldEmit: boolean,
    rawServerPageId?: string
  ): LivePageRecord {
    const rec = upsertPageRecordFromServer(
      this.deps.records,
      nextPage,
      this.normalizeNode(nextPage.nodeId),
      revision,
      rawServerPageId
    )
    if (shouldEmit) this.deps.emit()
    return rec
  }

  handleStreamEvent(rawNodeId: string, ev: BrowserStreamEvent): void {
    const nodeId = this.normalizeNode(rawNodeId)
    switch (ev.kind) {
      case BrowserEventKind.SNAPSHOT: {
        const snap = ev.snapshot
        if (!snap) return
        this.deps.kernels.set(nodeId, mapKernel(snap.kernel))

        const incomingServerIds = new Set(snap.pages.map((p) => p.id))
        const pruned: Array<{ id: string; page: BrowserPage }> = []
        for (const [id, rec] of [...this.deps.records.entries()]) {
          if (rec.page.nodeId === nodeId && rec.createdRemote && !incomingServerIds.has(serverPageIdOf(rec, id))) {
            pruned.push({ id, page: rec.page })
            this.deps.frameDecoder.disposeRecordBitmap(rec)
            this.deps.telemetry.forgetPage(id)
            this.deps.records.delete(id)
          }
        }
        const restored: BrowserPage[] = []
        for (const p of snap.pages) {
          const { page, rawServerId } = mapServerPageForNode(this.deps.records, p, nodeId, mapPageInfo)
          const rec = this.upsertPageFromServer(page, p.revision, false, rawServerId)
          if (!rec.tabAnnounced) {
            rec.tabAnnounced = true
            restored.push(rec.page)
          }
        }
        for (const dl of snap.downloads) {
          this.deps.stateClient.upsertDownload(mapDownload(dl, nodeId))
        }
        this.deps.stateClient.applyNodeShares(nodeId, snap.shares)
        this.deps.stateClient.applyServerSettings(nodeId, snap.settings)
        this.deps.stateClient.mergeHistory(nodeId, snap.history)
        this.deps.emit()
        for (const item of pruned) this.deps.onPageClosed(item.id, item.page)
        for (const page of restored) this.deps.onPageOpened(page, { activate: false, restore: true })
        break
      }

      case BrowserEventKind.KERNEL_UPDATED:
        if (ev.kernel) {
          this.deps.kernels.set(nodeId, mapKernel(ev.kernel))
          this.deps.emit()
        }
        break

      case BrowserEventKind.PAGE_OPENED:
        if (ev.page) {
          const { page, rawServerId } = mapServerPageForNode(this.deps.records, ev.page, nodeId, mapPageInfo)
          const rec = this.upsertPageFromServer(page, ev.page.revision, true, rawServerId)
          if (!rec.tabAnnounced) {
            rec.tabAnnounced = true
            this.deps.onPageOpened(rec.page, { activate: Boolean(ev.activateTab) })
          }
        }
        break

      case BrowserEventKind.PAGE_UPDATED:
        if (ev.page) {
          const { page, rawServerId } = mapServerPageForNode(this.deps.records, ev.page, nodeId, mapPageInfo)
          this.upsertPageFromServer(page, ev.page.revision, true, rawServerId)
        }
        break

      case BrowserEventKind.PAGE_CLOSED:
        if (ev.closedPageId) {
          const hit = findRecordByServerPageId(this.deps.records, nodeId, ev.closedPageId)
          if (hit && hit.record.page.nodeId === nodeId) {
            const prevPage = hit.record.page
            this.deps.frameDecoder.disposeRecordBitmap(hit.record)
            this.deps.telemetry.forgetPage(hit.frontendId)
            this.deps.records.delete(hit.frontendId)
            this.deps.emit()
            this.deps.onPageClosed(hit.frontendId, prevPage)
          }
        }
        break

      case BrowserEventKind.PAGE_EPHEMERAL:
        if (ev.ephemeral) {
          const hit = findRecordByServerPageId(this.deps.records, nodeId, ev.ephemeral.pageId)
          const rec = hit?.record
          if (rec && rec.page.nodeId === nodeId && rec.eventListeners.size > 0) {
            const mapped = mapEphemeralEvent(ev.ephemeral)
            if (mapped) {
              for (const fn of [...rec.eventListeners]) fn(mapped)
            }
          }
        }
        break

      case BrowserEventKind.FRAME:
        if (ev.frame) {
          void this.deps.frameDecoder.decodeAndDeliverFrame(nodeId, ev.frame)
        }
        break

      case BrowserEventKind.DOWNLOAD_UPDATED:
        if (ev.download) {
          this.deps.stateClient.upsertDownload(mapDownload(ev.download, nodeId))
          this.deps.emit()
        }
        break

      case BrowserEventKind.SHARES_UPDATED:
        this.deps.stateClient.applyNodeShares(nodeId, ev.shares)
        this.deps.emit()
        break

      case BrowserEventKind.SETTINGS_UPDATED:
        if (ev.settings) {
          this.deps.stateClient.applyServerSettings(nodeId, ev.settings)
          this.deps.emit()
        }
        break

      case BrowserEventKind.HISTORY_UPDATED:
        this.deps.stateClient.mergeHistory(nodeId, ev.history)
        this.deps.emit()
        break

      case BrowserEventKind.AGENT_NOTICE:
        if (ev.agentNotice) {
          this.deps.notify?.(ev.agentNotice.conversationId, ev.agentNotice.subject, ev.agentNotice.body)
        }
        break
    }
  }
}
