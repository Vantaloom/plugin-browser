import type { BrowserTransportStats } from "../api"

export const TELEMETRY_WINDOW_MS = 2500

export interface FrameTelemetrySampleInput {
  pageId: string
  byteLength: number
  mimeType: string
  sourceFramesTotal: bigint | number
  droppedFramesTotal: bigint | number
  lastAckRttMs: number
}

interface StoredFrameSample {
  atMs: number
  bytes: number
  sourceTotal: number
  droppedTotal: number
}

interface PageTelemetryBucket {
  samples: StoredFrameSample[]
  baselineSource: number
  baselineDropped: number
  latestSource: number
  latestDropped: number
  lastRttMs: number | null
  lastMimeType: "image/jpeg" | "image/png" | null
  hasReceivedFrame: boolean
}

export const EMPTY_TRANSPORT_STATS: BrowserTransportStats = Object.freeze({
  bytesPerSecond: 0,
  fps: 0,
  dropRatePercent: 0,
  rttMs: null,
  hasReceivedFrame: false,
  lastMimeType: null,
})

/**
 * Per-page rolling-window transport quality tracker for streamed Chromium viewports.
 * Measures real byte throughput, delivered FPS, undelivered/skipped frame percentage, and ACK RTT,
 * decaying rate/FPS cleanly to 0 when the page rests on a static lossless keyframe.
 */
export class BrowserFrameTelemetry {
  private readonly pages = new Map<string, PageTelemetryBucket>()

  recordFrame(input: FrameTelemetrySampleInput, nowMs = Date.now()): void {
    if (!input.pageId || input.byteLength <= 0) return
    let bucket = this.pages.get(input.pageId)
    const sourceTotal = Math.max(0, Number(input.sourceFramesTotal || 0))
    const droppedTotal = Math.max(0, Number(input.droppedFramesTotal || 0))

    if (!bucket) {
      bucket = {
        samples: [],
        baselineSource: sourceTotal > 0 ? Math.max(0, sourceTotal - 1) : 0,
        baselineDropped: 0,
        latestSource: sourceTotal,
        latestDropped: droppedTotal,
        lastRttMs: null,
        lastMimeType: null,
        hasReceivedFrame: false,
      }
      this.pages.set(input.pageId, bucket)
    }

    // Handle backend restart or page recreation on another node where counters reset
    if (sourceTotal < bucket.latestSource || droppedTotal < bucket.latestDropped) {
      bucket.samples = []
      bucket.baselineSource = sourceTotal > 0 ? Math.max(0, sourceTotal - 1) : 0
      bucket.baselineDropped = 0
    }

    bucket.hasReceivedFrame = true
    bucket.latestSource = sourceTotal
    bucket.latestDropped = droppedTotal
    if (input.lastAckRttMs > 0) {
      bucket.lastRttMs = input.lastAckRttMs
    }
    if (input.mimeType === "image/jpeg" || input.mimeType === "image/png") {
      bucket.lastMimeType = input.mimeType
    }

    bucket.samples.push({
      atMs: nowMs,
      bytes: input.byteLength,
      sourceTotal,
      droppedTotal,
    })
    this.pruneBucket(bucket, nowMs)
  }

  private pruneBucket(bucket: PageTelemetryBucket, nowMs: number): void {
    const cutoff = nowMs - TELEMETRY_WINDOW_MS
    while (bucket.samples.length > 0 && bucket.samples[0]!.atMs < cutoff) {
      const evicted = bucket.samples.shift()!
      bucket.baselineSource = evicted.sourceTotal
      bucket.baselineDropped = evicted.droppedTotal
    }
  }

  snapshot(pageId: string, nowMs = Date.now()): BrowserTransportStats {
    const bucket = this.pages.get(pageId)
    if (!bucket || !bucket.hasReceivedFrame) {
      return EMPTY_TRANSPORT_STATS
    }
    this.pruneBucket(bucket, nowMs)

    if (bucket.samples.length === 0) {
      const totalSource = bucket.latestSource + bucket.latestDropped
      const cumulativeDrop =
        bucket.latestSource > 0
          ? Math.min(100, Math.max(0, (bucket.latestDropped / Math.max(bucket.latestSource, totalSource)) * 100))
          : 0
      return {
        bytesPerSecond: 0,
        fps: 0,
        dropRatePercent: Math.round(cumulativeDrop * 10) / 10,
        rttMs: bucket.lastRttMs,
        hasReceivedFrame: true,
        lastMimeType: bucket.lastMimeType,
      }
    }

    let totalBytes = 0
    for (const s of bucket.samples) {
      totalBytes += s.bytes
    }
    const oldest = bucket.samples[0]!
    const spanSec = Math.max(0.5, Math.min(TELEMETRY_WINDOW_MS / 1000, (nowMs - oldest.atMs) / 1000 || 0.5))
    const bytesPerSecond = Math.round(totalBytes / spanSec)
    const fps = Math.round((bucket.samples.length / spanSec) * 10) / 10

    const deltaSource = Math.max(0, bucket.latestSource - bucket.baselineSource)
    const deltaDropped = Math.max(0, bucket.latestDropped - bucket.baselineDropped)
    const denom = Math.max(deltaSource, bucket.samples.length + deltaDropped)
    const dropRatePercent =
      denom > 0 ? Math.round(Math.min(100, Math.max(0, (deltaDropped / denom) * 100)) * 10) / 10 : 0

    return {
      bytesPerSecond,
      fps,
      dropRatePercent,
      rttMs: bucket.lastRttMs,
      hasReceivedFrame: true,
      lastMimeType: bucket.lastMimeType,
    }
  }

  forgetPage(pageId: string): void {
    this.pages.delete(pageId)
  }

  clear(): void {
    this.pages.clear()
  }
}
