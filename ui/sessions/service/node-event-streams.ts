import { create } from "@bufbuild/protobuf"
import { QosTier, StreamBrowserEventsRequestSchema } from "@vantaloom/contracts"

import type { BrowserNode } from "../api"
import { type BrowserRpcClient, makeTarget, nodeHeaders } from "./proto-mappers"

export type BrowserStreamEvent =
  Awaited<ReturnType<BrowserRpcClient["streamBrowserEvents"]>> extends AsyncIterable<infer T> ? T : never

export interface NodeEventStreamsDeps {
  subscriberId: string
  isConnected: () => boolean
  nodes: () => readonly BrowserNode[]
  rpc: () => BrowserRpcClient
  normalizeNodeId?: (nodeId?: string | null) => string
  onEvent: (nodeId: string, ev: BrowserStreamEvent) => void
  setTimeoutFn?: (fn: () => void, ms: number) => ReturnType<typeof globalThis.setTimeout>
  clearTimeoutFn?: (id: ReturnType<typeof globalThis.setTimeout>) => void
}

const RECONNECT_DELAY_MS = 900

/**
 * Manages per-node `streamBrowserEvents` subscriptions across local and remote LoomNet nodes.
 * Keeps active `AbortController`s and pending reconnect timers in dedicated `Map`s so
 * `stopAllNodeStreams()` reliably cancels every active stream and clears every pending timer!
 */
export class BrowserNodeEventStreams {
  private readonly activeStreams = new Map<string, AbortController>()
  private readonly reconnectTimers = new Map<string, ReturnType<typeof globalThis.setTimeout>>()
  private readonly deps: NodeEventStreamsDeps
  private readonly setTimeoutFn: (fn: () => void, ms: number) => ReturnType<typeof globalThis.setTimeout>
  private readonly clearTimeoutFn: (id: ReturnType<typeof globalThis.setTimeout>) => void

  constructor(deps: NodeEventStreamsDeps) {
    this.deps = deps
    this.setTimeoutFn = deps.setTimeoutFn ?? ((fn, ms) => globalThis.setTimeout(fn, ms))
    this.clearTimeoutFn = deps.clearTimeoutFn ?? ((id) => globalThis.clearTimeout(id))
  }

  private normalizeNode(nodeId?: string | null): string {
    return this.deps.normalizeNodeId
      ? this.deps.normalizeNodeId(nodeId)
      : (nodeId?.trim() || "local")
  }

  get pendingReconnectTimerCount(): number {
    return this.reconnectTimers.size
  }

  get activeStreamCount(): number {
    return this.activeStreams.size
  }

  activeNodeIds(): string[] {
    return [...new Set([...this.activeStreams.keys(), ...this.reconnectTimers.keys()])]
  }

  stopNodeStream(nodeId: string): void {
    const targetNode = this.normalizeNode(nodeId)
    const timer = this.reconnectTimers.get(targetNode)
    if (timer !== undefined) {
      this.clearTimeoutFn(timer)
      this.reconnectTimers.delete(targetNode)
    }
    const abort = this.activeStreams.get(targetNode)
    if (abort) {
      this.activeStreams.delete(targetNode)
      abort.abort()
    }
  }

  stopAllNodeStreams(): void {
    for (const timer of this.reconnectTimers.values()) {
      this.clearTimeoutFn(timer)
    }
    this.reconnectTimers.clear()

    for (const abort of this.activeStreams.values()) {
      abort.abort()
    }
    this.activeStreams.clear()
  }

  ensureNodeStream(nodeId: string): void {
    const targetNode = this.normalizeNode(nodeId)
    if (!this.deps.isConnected() || this.activeStreams.has(targetNode)) return
    const nodeObj = this.deps.nodes().find((n) => n.id === targetNode)
    if (nodeObj && !nodeObj.online) return

    const existingTimer = this.reconnectTimers.get(targetNode)
    if (existingTimer !== undefined) {
      this.clearTimeoutFn(existingTimer)
      this.reconnectTimers.delete(targetNode)
    }

    const abort = new AbortController()
    this.activeStreams.set(targetNode, abort)

    void (async () => {
      try {
        const stream = this.deps.rpc().streamBrowserEvents(
          create(StreamBrowserEventsRequestSchema, {
            target: makeTarget(targetNode, QosTier.P2_THROUGHPUT),
            subscriberId: `${this.deps.subscriberId}:${targetNode}`,
          }),
          {
            signal: abort.signal,
            headers: nodeHeaders(targetNode),
          }
        )
        for await (const ev of stream) {
          if (abort.signal.aborted) return
          this.deps.onEvent(targetNode, ev)
        }
      } catch {
        // Reconnect scheduled in finally when still connected and not aborted
      } finally {
        if (this.activeStreams.get(targetNode) === abort) {
          this.activeStreams.delete(targetNode)
        }
        if (!abort.signal.aborted && this.deps.isConnected() && !this.reconnectTimers.has(targetNode)) {
          const timer = this.setTimeoutFn(() => {
            this.reconnectTimers.delete(targetNode)
            if (this.deps.isConnected()) {
              this.ensureNodeStream(targetNode)
            }
          }, RECONNECT_DELAY_MS)
          this.reconnectTimers.set(targetNode, timer)
        }
      }
    })()
  }
}
