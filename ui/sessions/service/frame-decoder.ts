import { create } from "@bufbuild/protobuf"
import { AckBrowserFrameRequestSchema, type BrowserFramePayload, QosTier } from "@vantaloom/contracts"

import type { BrowserFrameTelemetry } from "./frame-telemetry"
import {
  type BrowserRpcClient,
  findRecordByServerPageId,
  type LivePageRecord,
  makeCmdMeta,
  nodeHeaders,
} from "./proto-mappers"

export interface FrameDecoderDeps {
  records: Map<string, LivePageRecord>
  rpc: () => BrowserRpcClient
  normalizeNodeId?: (nodeId?: string | null) => string
  telemetry?: BrowserFrameTelemetry
  decodeBitmapFn?: (blob: Blob) => Promise<ImageBitmap>
}

/**
 * Off-thread JPEG/PNG screencast frame decoder (`createImageBitmap`) with `(nodeId, serverPageId)`
 * cross-machine isolation, monotonic `frameSeq` ordering, explicit `AckBrowserFrame` backpressure,
 * and deterministic GPU `ImageBitmap` disposal.
 */
export class BrowserFrameDecoder {
  private readonly deps: FrameDecoderDeps

  constructor(deps: FrameDecoderDeps) {
    this.deps = deps
  }

  private normalizeNode(nodeId?: string | null): string {
    return this.deps.normalizeNodeId
      ? this.deps.normalizeNodeId(nodeId)
      : (nodeId?.trim() || "local")
  }

  disposeRecordBitmap(rec: LivePageRecord): void {
    rec.bitmap?.close?.()
    rec.bitmap = null
    rec.frame = null
  }

  disposeAllBitmaps(): void {
    for (const rec of this.deps.records.values()) {
      this.disposeRecordBitmap(rec)
    }
  }

  async decodeAndDeliverFrame(rawNodeId: string, payload: BrowserFramePayload): Promise<void> {
    const cleanNode = this.normalizeNode(rawNodeId)
    const hit = findRecordByServerPageId(this.deps.records, cleanNode, payload.pageId)
    const rec = hit?.record
    const frontendPageId = hit?.frontendId

    const ack = () => {
      void this.deps
        .rpc()
        .ackBrowserFrame(
          create(AckBrowserFrameRequestSchema, {
            meta: makeCmdMeta(QosTier.P1_CONTROL, cleanNode),
            pageId: payload.pageId,
            frameSeq: payload.frameSeq,
          }),
          { headers: nodeHeaders(cleanNode) }
        )
        .catch(() => {})
    }

    const decodeFn =
      this.deps.decodeBitmapFn ??
      (typeof createImageBitmap === "function" ? (b: Blob) => createImageBitmap(b) : undefined)

    if (!rec || !frontendPageId || rec.page.nodeId !== cleanNode || payload.imageData.byteLength === 0 || !decodeFn) {
      ack()
      return
    }
    if (payload.frameSeq <= rec.decodeSeq) {
      ack()
      return
    }
    // 运动中是 JPEG，静止下来是无损 PNG（规格 L48）；别的类型是服务那边出了错。
    if (payload.mimeType !== "image/jpeg" && payload.mimeType !== "image/png") {
      console.error(`[browser] page ${frontendPageId}: frame of unknown type "${payload.mimeType}"`)
      ack()
      return
    }

    try {
      this.deps.telemetry?.recordFrame({
        pageId: frontendPageId,
        byteLength: payload.imageData.byteLength,
        mimeType: payload.mimeType,
        sourceFramesTotal: payload.sourceFramesTotal,
        droppedFramesTotal: payload.droppedFramesTotal,
        lastAckRttMs: payload.lastAckRttMs,
      })
      const view = new Uint8Array(
        payload.imageData.buffer as ArrayBuffer,
        payload.imageData.byteOffset,
        payload.imageData.byteLength
      )
      const blob = new Blob([view], { type: payload.mimeType })
      const bitmap = await decodeFn(blob)
      ack()

      const currentHit = findRecordByServerPageId(this.deps.records, cleanNode, payload.pageId)
      const current = currentHit?.record
      if (!current || current !== rec || current.page.nodeId !== cleanNode || payload.frameSeq <= current.decodeSeq) {
        bitmap.close?.()
        return
      }
      current.decodeSeq = payload.frameSeq
      current.bitmap?.close?.()
      current.bitmap = bitmap
      current.frame = {
        image: bitmap,
        width: payload.width || bitmap.width,
        height: payload.height || bitmap.height,
        dpr: payload.dpr || 1,
      }
      for (const fn of [...current.frameListeners]) fn(current.frame)
    } catch (err) {
      console.error(`[browser] page ${frontendPageId}: frame ${payload.frameSeq} could not be decoded:`, err)
      ack()
    }
  }
}
