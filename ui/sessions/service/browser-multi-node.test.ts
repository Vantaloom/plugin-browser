import assert from "node:assert/strict"
import test from "node:test"
import { create } from "@bufbuild/protobuf"
import {
  BrowserEventKind,
  BrowserFramePayloadSchema,
  BrowserPageInfoSchema,
  BrowserProfileMode,
  BrowserSettingsInfoSchema,
  GetBrowserSnapshotResponseSchema,
  StreamBrowserEventsResponseSchema,
} from "@vantaloom/contracts"

import type {
  BrowserFrame,
  BrowserKernel,
  BrowserPage,
  BrowserSessionsService,
  BrowserSettings,
} from "../api"
import { registerMessages } from "@vantaloom/plugin-sdk/shared/i18n"

import { MESSAGES, NS } from "../i18n"
import { BrowserFrameDecoder } from "./frame-decoder"
import { BrowserFrameTelemetry } from "./frame-telemetry"
import { BrowserLeaseShareSettingsClient } from "./lease-share-settings-client"
import { BrowserPageInteractionClient } from "./page-interaction-client"
import { BrowserPageNavigationClient } from "./page-navigation-client"
import type { BrowserRpcClient, LivePageRecord } from "./proto-mappers"
import { createScopedBrowserSessionsView } from "./scoped-sessions-view"
import { BrowserStreamEventDispatcher } from "./stream-event-dispatcher"

registerMessages(NS, MESSAGES, "builtin.browser-sessions")

interface MockCallOpts {
  headers?: Record<string, string>
}

function createBrowserHarness(opts: {
  canonicalSelf?: string
  rpc: Record<string, (...args: never[]) => unknown>
}) {
  const canonicalSelf = opts.canonicalSelf ?? "node-self-112233445566"
  const normalizeNodeId = (id?: string | null): string => {
    const clean = id?.trim() || ""
    if (!clean || clean === "local" || clean === canonicalSelf) return "local"
    return clean
  }
  const records = new Map<string, LivePageRecord>()
  const kernels = new Map<string, BrowserKernel>()
  const telemetry = new BrowserFrameTelemetry()
  const openedPages: BrowserPage[] = []
  const closedPageIds: string[] = []
  const toastedErrors: string[] = []

  const rpcClient = {
    streamBrowserEvents: () => (async function* () {})(),
    ...opts.rpc,
  } as unknown as BrowserRpcClient

  const frameDecoder = new BrowserFrameDecoder({
    records,
    rpc: () => rpcClient,
    normalizeNodeId,
    telemetry,
    decodeBitmapFn: async () =>
      ({
        width: 1280,
        height: 720,
        close: () => {},
      }) as unknown as ImageBitmap,
  })

  let dispatcher!: BrowserStreamEventDispatcher

  const stateClient = new BrowserLeaseShareSettingsClient({
    isConnected: () => true,
    records,
    kernels,
    rpc: () => rpcClient,
    normalizeNodeId,
    ensureNodeStream: () => {},
    conversationNodeId: () => "local",
    upsertPageFromServer: (page, rev, shouldEmit, rawServerId) =>
      dispatcher.upsertPageFromServer(page, rev, shouldEmit, rawServerId),
    toastError: (msg) => toastedErrors.push(msg),
    emit: () => {},
  })

  dispatcher = new BrowserStreamEventDispatcher({
    records,
    kernels,
    frameDecoder,
    telemetry,
    stateClient,
    normalizeNodeId,
    emit: () => {},
    onPageOpened: (p) => openedPages.push(p),
    onPageClosed: (id) => closedPageIds.push(id),
  })

  const navClient = new BrowserPageNavigationClient({
    isConnected: () => true,
    records,
    rpc: () => rpcClient,
    normalizeNodeId,
    ensureNodeStream: () => {},
    conversationNodeId: () => "local",
    upsertPageFromServer: (page, rev, shouldEmit, rawServerId) =>
      dispatcher.upsertPageFromServer(page, rev, shouldEmit, rawServerId),
    disposeBitmap: (rec) => frameDecoder.disposeRecordBitmap(rec),
    toastError: (msg) => toastedErrors.push(msg),
    emit: () => {},
  })

  const interactionClient = new BrowserPageInteractionClient({
    isConnected: () => true,
    records,
    rpc: () => rpcClient,
    normalizeNodeId,
    toastError: (msg) => toastedErrors.push(msg),
    emit: () => {},
  })

  const scopedViews = new Map<string, BrowserSessionsService>()
  const rootService = {
    forNode: (nodeId: string): BrowserSessionsService => {
      const clean = normalizeNodeId(nodeId)
      if (clean === "local") return rootService
      let v = scopedViews.get(clean)
      if (!v) {
        v = createScopedBrowserSessionsView(rootService, clean)
        scopedViews.set(clean, v)
      }
      return v
    },
    subscribe: () => () => {},
    nodes: () => [
      { id: "local", name: "Local", local: true, online: true },
      { id: "node-peer-b", name: "Linux Peer B", local: false, online: true },
    ],
    kernel: (id: string) => kernels.get(normalizeNodeId(id)) ?? { state: "unknown" },
    prepareKernel: (id: string) => stateClient.prepareKernel(id),
    cancelKernelDownload: (id: string) => stateClient.cancelKernelDownload(id),
    get: (id: string) => records.get(id)?.page,
    open: (convId: string, o?: Parameters<BrowserSessionsService["open"]>[1]) => navClient.open(convId, o),
    close: (id: string) => navClient.close(id),
    navigate: (id: string, url: string) => navClient.navigate(id, url),
    onFrame: (id: string, fn: (f: BrowserFrame) => void) => {
      const rec = records.get(id)
      if (!rec) return () => {}
      rec.frameListeners.add(fn)
      return () => rec.frameListeners.delete(fn)
    },
    shares: (c?: string, n?: string) => stateClient.shares(c, n),
    share: (c: string, site: string, n?: string) => stateClient.share(c, site, n),
    revokeShare: (id: string, n?: string) => stateClient.revokeShare(id, n),
    find: (id: string, q: string, o?: { backwards?: boolean }) => interactionClient.find(id, q, o),
    settings: (n?: string) => stateClient.settings(n),
    updateSettings: (patch: Partial<BrowserSettings>, n?: string) => stateClient.updateSettings(patch, n),
    suggestions: (c: string, q: string, n?: string) => stateClient.suggestions(c, q, n),
  } as unknown as BrowserSessionsService

  return { dispatcher, frameDecoder, rootService, openedPages, closedPageIds, toastedErrors }
}

test("C-04: cross-machine colliding bare 'page-1' isolates tabs, page updates, closes, outbound RPCs, and video frames per node", async () => {
  const navigatedCalls: Array<{ pageId: string; url: string; headerNode: string }> = []
  const closedCalls: Array<{ pageId: string; headerNode: string }> = []
  const ackCalls: Array<{ pageId: string; seq: bigint; headerNode: string }> = []

  const { dispatcher, rootService, openedPages, closedPageIds } = createBrowserHarness({
    canonicalSelf: "node-self-aabbccddeeff",
    rpc: {
      navigateBrowserPage: async (req: { pageId?: string; url?: string }, callOpts?: MockCallOpts) => {
        navigatedCalls.push({
          pageId: req.pageId ?? "",
          url: req.url ?? "",
          headerNode: callOpts?.headers?.["X-Vantaloom-Node-Id"] ?? "local",
        })
        return {}
      },
      closeBrowserPage: async (req: { pageId?: string }, callOpts?: MockCallOpts) => {
        closedCalls.push({
          pageId: req.pageId ?? "",
          headerNode: callOpts?.headers?.["X-Vantaloom-Node-Id"] ?? "local",
        })
        return {}
      },
      ackBrowserFrame: async (req: { pageId?: string; frameSeq?: bigint }, callOpts?: MockCallOpts) => {
        ackCalls.push({
          pageId: req.pageId ?? "",
          seq: req.frameSeq ?? 0n,
          headerNode: callOpts?.headers?.["X-Vantaloom-Node-Id"] ?? "local",
        })
        return {}
      },
    },
  })

  // 1. Local stream (arriving with canonical self node ID!) opens bare "page-1"
  dispatcher.handleStreamEvent(
    "node-self-aabbccddeeff",
    create(StreamBrowserEventsResponseSchema, {
      kind: BrowserEventKind.PAGE_OPENED,
      activateTab: true,
      page: create(BrowserPageInfoSchema, {
        id: "page-1",
        nodeId: "node-self-aabbccddeeff",
        conversationId: "conv-local",
        url: "https://local.example",
        title: "Local Tab",
        revision: 1n,
      }),
    })
  )

  // 2. Remote Machine B ("node-peer-b") ALSO opens bare "page-1"!
  dispatcher.handleStreamEvent(
    "node-peer-b",
    create(StreamBrowserEventsResponseSchema, {
      kind: BrowserEventKind.PAGE_OPENED,
      activateTab: true,
      page: create(BrowserPageInfoSchema, {
        id: "page-1",
        nodeId: "local",
        conversationId: "conv-remote",
        url: "https://remote.example",
        title: "Remote Tab",
        revision: 1n,
      }),
    })
  )

  assert.equal(openedPages.length, 2, "two distinct tabs opened without clobbering")

  const localPage = rootService.get("page-1")
  const remotePage = rootService.get("node-peer-b:page-1")
  assert.ok(localPage)
  assert.ok(remotePage)
  assert.equal(localPage.nodeId, "local")
  assert.equal(localPage.url, "https://local.example")
  assert.equal(remotePage.nodeId, "node-peer-b")
  assert.equal(remotePage.url, "https://remote.example")

  // 3. Outbound navigate on remotePage sends raw serverPageId ("page-1") to "node-peer-b" without touching localPage!
  rootService.navigate(remotePage.id, "https://remote.example/next")
  await new Promise((r) => setTimeout(r, 10))
  assert.deepEqual(navigatedCalls, [
    { pageId: "page-1", url: "https://remote.example/next", headerNode: "node-peer-b" },
  ])
  assert.equal(rootService.get("page-1")?.url, "https://local.example")

  // 4. Snapshot reconciliation on "node-peer-b" preserves live remote "page-1" (matches serverPageId, never falsely prunes!)
  dispatcher.handleStreamEvent(
    "node-peer-b",
    create(StreamBrowserEventsResponseSchema, {
      kind: BrowserEventKind.SNAPSHOT,
      snapshot: create(GetBrowserSnapshotResponseSchema, {
        pages: [
          create(BrowserPageInfoSchema, {
            id: "page-1",
            nodeId: "local",
            conversationId: "conv-remote",
            url: "https://remote.example/next",
            title: "Remote Next",
            revision: 2n,
          }),
        ],
      }),
    })
  )
  assert.equal(rootService.get("node-peer-b:page-1")?.title, "Remote Next")
  assert.equal(rootService.get("page-1")?.title, "Local Tab")

  // 5. Video frame decoder isolation via FRAME stream event: Machine B's "page-1" frame NEVER blends onto Machine A's canvas!
  const localFrames: BrowserFrame[] = []
  const remoteFrames: BrowserFrame[] = []
  rootService.onFrame("page-1", (f) => localFrames.push(f))
  rootService.onFrame("node-peer-b:page-1", (f) => remoteFrames.push(f))

  dispatcher.handleStreamEvent(
    "node-peer-b",
    create(StreamBrowserEventsResponseSchema, {
      kind: BrowserEventKind.FRAME,
      frame: create(BrowserFramePayloadSchema, {
        pageId: "page-1",
        frameSeq: 1n,
        width: 1280,
        height: 720,
        dpr: 1,
        mimeType: "image/jpeg",
        imageData: new Uint8Array([0xff, 0xd8, 0xff, 0xd9]),
      }),
    })
  )
  await new Promise((r) => setTimeout(r, 15))

  assert.equal(localFrames.length, 0, "local canvas received zero frames from remote Machine B")
  assert.equal(remoteFrames.length, 1, "remote Machine B canvas received its decoded frame")
  assert.deepEqual(ackCalls, [{ pageId: "page-1", seq: 1n, headerNode: "node-peer-b" }])

  // 6. Remote PAGE_CLOSED closes ONLY "node-peer-b:page-1", leaving local "page-1" alive!
  dispatcher.handleStreamEvent(
    "node-peer-b",
    create(StreamBrowserEventsResponseSchema, {
      kind: BrowserEventKind.PAGE_CLOSED,
      closedPageId: "page-1",
    })
  )
  assert.deepEqual(closedPageIds, ["node-peer-b:page-1"])
  assert.equal(rootService.get("node-peer-b:page-1"), undefined)
  assert.equal(rootService.get("page-1")?.url, "https://local.example")

  rootService.close("page-1")
  assert.deepEqual(closedCalls, [{ pageId: "page-1", headerNode: "local" }])
})

test("H-07: BrowserSessionsService.forNode isolates per-machine browser settings and routes updateBrowserSettings to remote node", async () => {
  const settingsCalls: Array<{ engine: string; headerNode: string }> = []
  const { dispatcher, rootService } = createBrowserHarness({
    rpc: {
      updateBrowserSettings: async (req: { searchEngine?: string }, callOpts?: MockCallOpts) => {
        settingsCalls.push({
          engine: req.searchEngine ?? "",
          headerNode: callOpts?.headers?.["X-Vantaloom-Node-Id"] ?? "local",
        })
        return {}
      },
    },
  })

  assert.equal(rootService.forNode!("local"), rootService)

  dispatcher.handleStreamEvent(
    "local",
    create(StreamBrowserEventsResponseSchema, {
      kind: BrowserEventKind.SETTINGS_UPDATED,
      settings: create(BrowserSettingsInfoSchema, { searchEngine: "bing" }),
    })
  )
  dispatcher.handleStreamEvent(
    "node-peer-b",
    create(StreamBrowserEventsResponseSchema, {
      kind: BrowserEventKind.SETTINGS_UPDATED,
      settings: create(BrowserSettingsInfoSchema, { searchEngine: "duckduckgo" }),
    })
  )

  const remoteView = rootService.forNode!("node-peer-b")
  assert.equal(rootService.settings().searchEngine, "bing")
  assert.equal(remoteView.settings().searchEngine, "duckduckgo")

  remoteView.updateSettings({ searchEngine: "google" })
  await new Promise((r) => setTimeout(r, 10))

  assert.equal(remoteView.settings().searchEngine, "google")
  assert.equal(rootService.settings().searchEngine, "bing")
  assert.deepEqual(settingsCalls, [{ engine: "google", headerNode: "node-peer-b" }])
})

test("MEDIUM-2 & LOW-2: isolates per-node login-share state/grant/revoke when both machines visit github.com, and toasts non-abort find() errors", async () => {
  const grantCalls: Array<{ site: string; headerNode: string }> = []
  const revokeCalls: Array<{ shareId: string; headerNode: string }> = []
  let failFindWithAbort = false

  const { dispatcher, rootService, toastedErrors } = createBrowserHarness({
    rpc: {
      grantBrowserShare: async (
        req: { conversationId?: string; site?: string },
        callOpts?: MockCallOpts
      ) => {
        const headerNode = callOpts?.headers?.["X-Vantaloom-Node-Id"] ?? "local"
        grantCalls.push({ site: req.site ?? "", headerNode })
        // Both nodes return identical wire share ID "sh-github" to verify zero ID collision
        return {
          shares: [
            {
              id: "sh-github",
              conversationId: req.conversationId ?? "conv-1",
              site: req.site ?? "github.com",
              grantedAtUnixMs: 1000n,
              via: "user",
            },
          ],
        }
      },
      revokeBrowserShare: async (req: { shareId?: string }, callOpts?: MockCallOpts) => {
        const headerNode = callOpts?.headers?.["X-Vantaloom-Node-Id"] ?? "local"
        revokeCalls.push({ shareId: req.shareId ?? "", headerNode })
        return { shares: [] }
      },
      findInBrowserPage: async () => {
        if (failFindWithAbort) {
          const abortErr = new Error("The operation was aborted")
          abortErr.name = "AbortError"
          throw abortErr
        }
        throw new Error("CDP target crashed during find")
      },
    },
  })

  // Open isolated github.com tab on BOTH local (inserted first in records!) and node-peer-b
  for (const nodeId of ["local", "node-peer-b"]) {
    dispatcher.handleStreamEvent(
      nodeId,
      create(StreamBrowserEventsResponseSchema, {
        kind: BrowserEventKind.PAGE_OPENED,
        activateTab: false,
        page: create(BrowserPageInfoSchema, {
          id: "tab-gh",
          nodeId,
          conversationId: "conv-1",
          url: "https://github.com/vantaloom/ui",
          title: "GitHub",
          profile: BrowserProfileMode.ISOLATED,
          revision: 1n,
        }),
      })
    )
  }

  // 1. Sharing on local does NOT leak "Shared login" to node-peer-b
  rootService.share("conv-1", "github.com", "local")
  await new Promise((r) => setTimeout(r, 10))
  assert.deepEqual(grantCalls, [{ site: "github.com", headerNode: "local" }])
  assert.equal(rootService.shares("conv-1", "local").length, 1)
  assert.equal(rootService.shares("conv-1", "node-peer-b").length, 0)

  // 2. Sharing from node-peer-b's address bar routes GrantBrowserShare to node-peer-b (not local!)
  rootService.share("conv-1", "github.com", "node-peer-b")
  await new Promise((r) => setTimeout(r, 10))
  assert.deepEqual(grantCalls, [
    { site: "github.com", headerNode: "local" },
    { site: "github.com", headerNode: "node-peer-b" },
  ])
  assert.equal(rootService.shares("conv-1", "local").length, 1)
  assert.equal(rootService.shares("conv-1", "node-peer-b").length, 1)
  assert.equal(rootService.shares("conv-1").length, 2, "global shares view preserves both nodes without collision")

  // 3. Unsharing on node-peer-b sends raw server shareId ("sh-github") to node-peer-b and leaves local's share intact!
  const remoteShare = rootService.shares("conv-1", "node-peer-b")[0]!
  assert.notEqual(remoteShare.id, "sh-github")
  rootService.revokeShare(remoteShare.id, "node-peer-b")
  await new Promise((r) => setTimeout(r, 10))
  assert.deepEqual(revokeCalls, [{ shareId: "sh-github", headerNode: "node-peer-b" }])
  assert.equal(rootService.shares("conv-1", "node-peer-b").length, 0)
  assert.equal(rootService.shares("conv-1", "local").length, 1, "local share must remain active")

  // 4. [LOW-2] find() surfaces non-abort RPC errors via toastError and ignores AbortError
  rootService.find("node-peer-b:tab-gh", "needle")
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(toastedErrors.length, 1)
  assert.match(toastedErrors[0]!, /CDP target crashed during find/)

  failFindWithAbort = true
  rootService.find("node-peer-b:tab-gh", "aborted")
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(toastedErrors.length, 1, "AbortError must not trigger toastError")
})
