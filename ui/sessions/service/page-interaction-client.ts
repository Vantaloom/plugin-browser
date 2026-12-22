import { create } from "@bufbuild/protobuf"
import {
  AnswerBrowserPopupRequestSchema,
  BrowserInputKind,
  BrowserUploadFileSchema,
  CopyBrowserSelectionRequestSchema,
  FindInBrowserPageRequestSchema,
  InspectBrowserPointRequestSchema,
  QosTier,
  SendBrowserInputRequestSchema,
  StopFindInBrowserPageRequestSchema,
} from "@vantaloom/contracts"

import { t } from "@vantaloom/plugin-sdk/shared/i18n"

import type { BrowserInput, BrowserPointInfo, BrowserPopupAnswer } from "../api"
import { NS } from "../i18n"
import { PageInputQueue } from "./input-queue"
import {
  type BrowserRpcClient,
  type LivePageRecord,
  makeCmdMeta,
  makeTarget,
  nodeHeaders,
  serverPageIdOf,
} from "./proto-mappers"

function errorMessage(err: unknown): string {
  return err instanceof Error ? err.message : String(err)
}

function isAbortError(err: unknown): boolean {
  return (
    err instanceof Error &&
    (err.name === "AbortError" || /\babort(?:ed)?\b|\bcancel(?:ed|led)?\b/i.test(err.message))
  )
}

export interface PageInteractionDeps {
  isConnected: () => boolean
  records: Map<string, LivePageRecord>
  rpc: () => BrowserRpcClient
  normalizeNodeId?: (nodeId?: string | null) => string
  toastError: (message: string) => void
  emit: () => void
}

export class BrowserPageInteractionClient {
  private readonly deps: PageInteractionDeps
  /** 每个网页一条输入队列（见 input-queue.ts）。 */
  private readonly queues = new WeakMap<LivePageRecord, PageInputQueue>()

  constructor(deps: PageInteractionDeps) {
    this.deps = deps
  }

  private normalizeNode(nodeId?: string | null): string {
    return this.deps.normalizeNodeId
      ? this.deps.normalizeNodeId(nodeId)
      : (nodeId?.trim() || "local")
  }

  input(pageId: string, input: BrowserInput): void {
    if (!this.deps.isConnected()) return
    const rec = this.deps.records.get(pageId)
    if (!rec || rec.page.control === "agent" || rec.page.popups.length > 0) return
    this.queueOf(pageId, rec).push(input)
  }

  private queueOf(pageId: string, rec: LivePageRecord): PageInputQueue {
    let queue = this.queues.get(rec)
    if (!queue) {
      queue = new PageInputQueue(
        (next) => this.sendInput(rec, pageId, next),
        (failed, err) => console.error(`[browser] page ${pageId}: ${failed.type} input failed:`, err)
      )
      this.queues.set(rec, queue)
    }
    return queue
  }

  /** 读网页状态之前等这一页之前的输入都送到（见 PageInputQueue.idle）。 */
  private async afterInput(pageId: string, rec: LivePageRecord): Promise<void> {
    await this.queueOf(pageId, rec).idle()
  }

  private async sendInput(rec: LivePageRecord, pageId: string, input: BrowserInput): Promise<void> {
    const nodeId = this.normalizeNode(rec.page.nodeId)
    const serverPageId = serverPageIdOf(rec, pageId)
    const req = create(SendBrowserInputRequestSchema, {
      meta: makeCmdMeta(QosTier.P0_INTERACTIVE, nodeId),
      pageId: serverPageId,
    })

    switch (input.type) {
      case "mouse":
        req.kind = BrowserInputKind.MOUSE
        req.mouseAction = input.action
        req.x = input.x
        req.y = input.y
        req.button = input.button
        req.clickCount = input.clickCount
        req.modifiers = input.modifiers
        break
      case "leave":
        req.kind = BrowserInputKind.LEAVE
        break
      case "wheel":
        req.kind = BrowserInputKind.WHEEL
        req.x = input.x
        req.y = input.y
        req.deltaX = input.deltaX
        req.deltaY = input.deltaY
        req.modifiers = input.modifiers
        break
      case "key":
        req.kind = BrowserInputKind.KEY
        req.keyAction = input.action
        req.key = input.key
        req.code = input.code
        req.modifiers = input.modifiers
        break
      case "text":
        req.kind = BrowserInputKind.TEXT
        req.text = input.text
        break
    }

    await this.deps.rpc().sendBrowserInput(req, { headers: nodeHeaders(nodeId, QosTier.P0_INTERACTIVE) })
  }

  async inspectPoint(pageId: string, x: number, y: number): Promise<BrowserPointInfo> {
    if (!this.deps.isConnected()) return { editable: false }
    const rec = this.deps.records.get(pageId)
    if (!rec) return { editable: false }
    await this.afterInput(pageId, rec)
    const nodeId = this.normalizeNode(rec.page.nodeId)
    const serverPageId = serverPageIdOf(rec, pageId)
    try {
      const res = await this.deps.rpc().inspectBrowserPoint(
        create(InspectBrowserPointRequestSchema, {
          target: makeTarget(nodeId, QosTier.P2_THROUGHPUT),
          pageId: serverPageId,
          x,
          y,
        }),
        { headers: nodeHeaders(nodeId, QosTier.P2_THROUGHPUT) }
      )
      return {
        link: res.link || undefined,
        editable: res.editable,
      }
    } catch {
      return { editable: false }
    }
  }

  async copySelection(pageId: string): Promise<string> {
    if (!this.deps.isConnected()) return ""
    const rec = this.deps.records.get(pageId)
    if (!rec) return ""
    await this.afterInput(pageId, rec)
    const nodeId = this.normalizeNode(rec.page.nodeId)
    const serverPageId = serverPageIdOf(rec, pageId)
    try {
      const res = await this.deps.rpc().copyBrowserSelection(
        create(CopyBrowserSelectionRequestSchema, {
          target: makeTarget(nodeId, QosTier.P0_INTERACTIVE),
          pageId: serverPageId,
        }),
        { headers: nodeHeaders(nodeId) }
      )
      return res.text
    } catch {
      return ""
    }
  }

  /**
   * Answers a JS dialog / permission / select / file-chooser / share-access popup.
   * NEVER dismisses the popup from `rec.page.popups` before `answerBrowserPopup` RPC succeeds
   * (avoiding a permanent CDP renderer deadlock if the RPC fails), and surfaces `toast.error` on failure!
   */
  answerPopup(pageId: string, popupId: string, answer: BrowserPopupAnswer): void {
    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return
    }
    const rec = this.deps.records.get(pageId)
    if (!rec) return
    const nodeId = this.normalizeNode(rec.page.nodeId)
    const serverPageId = serverPageIdOf(rec, pageId)

    void (async () => {
      try {
        const uploads = []
        if (answer.accept && answer.files?.length) {
          for (const f of answer.files) {
            const buf = await f.arrayBuffer()
            uploads.push(
              create(BrowserUploadFileSchema, {
                name: f.name,
                mimeType: f.type,
                data: new Uint8Array(buf),
              })
            )
          }
        }
        await this.deps.rpc().answerBrowserPopup(
          create(AnswerBrowserPopupRequestSchema, {
            meta: makeCmdMeta(QosTier.P0_INTERACTIVE, nodeId),
            pageId: serverPageId,
            popupId,
            accept: answer.accept,
            value: answer.value ?? "",
            index: answer.index ?? -1,
            indices: answer.indices ? [...answer.indices] : [],
            files: uploads,
          }),
          { headers: nodeHeaders(nodeId) }
        )
        const cur = this.deps.records.get(pageId)
        if (cur && cur.page.popups.some((p) => p.id === popupId)) {
          cur.page = {
            ...cur.page,
            popups: cur.page.popups.filter((p) => p.id !== popupId),
          }
          this.deps.emit()
        }
      } catch (err) {
        this.deps.toastError(t(NS, "error.answerPopup", { message: errorMessage(err) }))
      }
    })()
  }

  find(pageId: string, query: string, options: { backwards?: boolean } = {}): void {
    if (!this.deps.isConnected()) {
      this.deps.toastError(t(NS, "error.disconnected"))
      return
    }
    const rec = this.deps.records.get(pageId)
    if (!rec) return
    const nodeId = this.normalizeNode(rec.page.nodeId)
    const serverPageId = serverPageIdOf(rec, pageId)
    void this.deps
      .rpc()
      .findInBrowserPage(
        create(FindInBrowserPageRequestSchema, {
          meta: makeCmdMeta(QosTier.P1_CONTROL, nodeId),
          pageId: serverPageId,
          query,
          backwards: Boolean(options.backwards),
        }),
        { headers: nodeHeaders(nodeId) }
      )
      .catch((err: unknown) => {
        if (isAbortError(err)) return
        this.deps.toastError(t(NS, "error.find", { message: errorMessage(err) }))
      })
  }

  stopFind(pageId: string): void {
    if (!this.deps.isConnected()) return
    const rec = this.deps.records.get(pageId)
    if (!rec) return
    const nodeId = this.normalizeNode(rec.page.nodeId)
    const serverPageId = serverPageIdOf(rec, pageId)
    void this.deps
      .rpc()
      .stopFindInBrowserPage(
        create(StopFindInBrowserPageRequestSchema, {
          meta: makeCmdMeta(QosTier.P1_CONTROL, nodeId),
          pageId: serverPageId,
        }),
        { headers: nodeHeaders(nodeId) }
      )
      .catch(() => {})
  }
}
