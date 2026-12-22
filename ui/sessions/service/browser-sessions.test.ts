import assert from "node:assert/strict"
import test from "node:test"
import { create } from "@bufbuild/protobuf"
import {
  BrowserControlOwner,
  BrowserEphemeralEventSchema,
  BrowserKernelInfoSchema,
  BrowserKernelPhase,
  BrowserPageInfoSchema,
  OpenBrowserPageResponseSchema,
} from "@vantaloom/contracts"

import { registerMessages, setLocale } from "@vantaloom/plugin-sdk/shared/i18n"

import type { BrowserPage } from "../api"
import { MESSAGES, NS } from "../i18n"
import { BUILTIN_SEARCH_ENGINES } from "../url-helpers"
import { BrowserLeaseShareSettingsClient } from "./lease-share-settings-client"
import { BrowserNodeEventStreams } from "./node-event-streams"
import { BrowserPageInteractionClient } from "./page-interaction-client"
import { BrowserPageNavigationClient } from "./page-navigation-client"
import {
  type BrowserRpcClient,
  type LivePageRecord,
  mapEphemeralEvent,
  mapKernel,
  mapPageInfo,
} from "./proto-mappers"

test("proto-mappers & BUILTIN_SEARCH_ENGINES: preserves 'key' agent action, zero fake '134.0.0.0', and dynamic locale labels", () => {
  const unreg = registerMessages(NS, MESSAGES, "builtin.browser-sessions")
  try {
    setLocale("zh")
    assert.equal(BUILTIN_SEARCH_ENGINES[0]!.name, "必应")
    setLocale("en")
    assert.equal(BUILTIN_SEARCH_ENGINES[0]!.name, "Bing")
  } finally {
    setLocale("zh")
    unreg()
  }

  const readyKernel = mapKernel(
    create(BrowserKernelInfoSchema, {
      phase: BrowserKernelPhase.READY,
      product: "Chromium",
      version: "",
    })
  )
  assert.equal(readyKernel.state, "ready")
  if (readyKernel.state === "ready") {
    assert.equal(readyKernel.version, "")
  }

  const keyEv = mapEphemeralEvent(
    create(BrowserEphemeralEventSchema, {
      pageId: "p1",
      eventType: "agent",
      agentAction: { id: "a1", actionType: "key", x: 10, y: 20, label: "Enter" },
    })
  )
  assert.equal(keyEv?.type, "agent")
  if (keyEv?.type === "agent") {
    assert.equal(keyEv.action.type, "key")
  }

  // The agent's browser tools: a select step keeps its own bubble; a coordinate click has a point but no box.
  const selectEv = mapEphemeralEvent(
    create(BrowserEphemeralEventSchema, {
      pageId: "p1",
      eventType: "agent",
      agentAction: { id: "a2", actionType: "select", x: 5, y: 6, label: "Pro", bbox: { x: 1, y: 2, width: 30, height: 10 } },
    })
  )
  assert.ok(selectEv?.type === "agent" && selectEv.action.type === "select" && selectEv.action.bbox?.width === 30)
})

test("proto-mappers: agentBusy tells driving from merely holding", () => {
  const base = { id: "p9", nodeId: "local", conversationId: "c1", control: BrowserControlOwner.AGENT, agentName: "Coder" }
  const busy = mapPageInfo(create(BrowserPageInfoSchema, { ...base, agentBusy: true }), "local")
  const holding = mapPageInfo(create(BrowserPageInfoSchema, base), "local")
  assert.equal(busy.control, "agent")
  assert.equal(busy.agentBusy, true)
  assert.equal(holding.agentBusy, false)
  assert.equal(holding.agentName, "Coder")
})

test("BrowserNodeEventStreams: tracks reconnect timers in Map and clears all pending timers on stopAllNodeStreams", async () => {
  const scheduled: number[] = []
  const cleared: number[] = []
  let nextId = 100

  const rpc = {
    streamBrowserEvents() {
      return (async function* () {
        if (false) yield undefined as never
        throw new Error("stream closed")
      })()
    },
  } as unknown as BrowserRpcClient

  const streams = new BrowserNodeEventStreams({
    subscriberId: "sub",
    isConnected: () => true,
    nodes: () => [
      { id: "local", name: "Local", local: true, online: true },
      { id: "remote-1", name: "Remote 1", local: false, online: true },
    ],
    rpc: () => rpc,
    onEvent: () => {},
    setTimeoutFn: () => {
      const id = nextId++
      scheduled.push(id)
      return id as unknown as ReturnType<typeof setTimeout>
    },
    clearTimeoutFn: (id) => {
      cleared.push(id as unknown as number)
    },
  })

  streams.ensureNodeStream("local")
  streams.ensureNodeStream("remote-1")
  await new Promise((r) => setTimeout(r, 10))

  assert.equal(scheduled.length, 2)
  assert.equal(streams.pendingReconnectTimerCount, 2)

  streams.stopAllNodeStreams()
  assert.equal(streams.pendingReconnectTimerCount, 0)
  assert.deepEqual(cleared.sort(), scheduled.sort())
})

test("BrowserPageInteractionClient.answerPopup: keeps popup open until RPC succeeds to prevent CDP dialog deadlock", async () => {
  const toasted: string[] = []
  let shouldFail = true

  const records = new Map<string, LivePageRecord>()
  const page: BrowserPage = {
    id: "p1",
    nodeId: "local",
    conversationId: "c1",
    url: "https://example.com",
    title: "Example",
    loading: false,
    progress: 1,
    canGoBack: false,
    canGoForward: false,
    security: "secure",
    zoom: 1,
    control: "idle",
    agentBusy: false,
    profile: "personal",
    crashed: false,
    popups: [{ kind: "dialog", id: "dlg-1", type: "confirm", message: "Proceed?", origin: "example.com" }],
  }
  records.set("p1", {
    page,
    serverRevision: 1n,
    createdRemote: true,
    tabAnnounced: true,
    openReady: Promise.resolve(),
    pendingLocalNavUrl: null,
    frame: null,
    bitmap: null,
    decodeSeq: 0n,
    frameListeners: new Set(),
    eventListeners: new Set(),
    viewport: { width: 800, height: 600, dpr: 1 },
    visible: true,
    viewportError: "",
  })

  const rpc = {
    async answerBrowserPopup() {
      if (shouldFail) throw new Error("CDP channel busy")
      return {}
    },
  } as unknown as BrowserRpcClient

  const client = new BrowserPageInteractionClient({
    isConnected: () => true,
    records,
    rpc: () => rpc,
    toastError: (msg) => toasted.push(msg),
    emit: () => {},
  })

  // 1. Failing RPC must NOT remove dlg-1 from popups!
  client.answerPopup("p1", "dlg-1", { accept: true })
  assert.equal(records.get("p1")!.page.popups.length, 1)
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(records.get("p1")!.page.popups.length, 1)
  assert.equal(toasted.length, 1)

  // 2. Subsequent retry succeeds -> removes dlg-1 AFTER RPC resolves
  shouldFail = false
  client.answerPopup("p1", "dlg-1", { accept: true })
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(records.get("p1")!.page.popups.length, 0)
})

test("BrowserPageNavigationClient: marks open('') & navigate errors as crashed, and moveToNode opens nextNode BEFORE closing oldNode", async () => {
  const toasted: string[] = []
  const callOrder: string[] = []
  let failOpen = true
  let failMoveTarget = true

  const records = new Map<string, LivePageRecord>()
  const rpc = {
    async openBrowserPage(req: { clientPageId: string; meta?: { targetNodeId?: string }; url: string }) {
      const target = req.meta?.targetNodeId ?? "local"
      callOrder.push(`open:${target}`)
      if (target === "local" && failOpen) throw new Error("chromium launch failed")
      if (target !== "local" && failMoveTarget) throw new Error("remote node unreachable")
      return create(OpenBrowserPageResponseSchema, {
        page: create(BrowserPageInfoSchema, {
          id: req.clientPageId,
          nodeId: target,
          conversationId: "c1",
          url: req.url,
          revision: 2n,
        }),
      })
    },
    async navigateBrowserPage() {
      throw new Error("ERR_NAME_NOT_RESOLVED")
    },
    async closeBrowserPage(_req: unknown, opts?: { headers?: Record<string, string> }) {
      const node = opts?.headers?.["X-Vantaloom-Node-Id"] ?? "local"
      callOrder.push(`close:${node}`)
      return {}
    },
  } as unknown as BrowserRpcClient

  const upsertPageFromServer = (nextPage: BrowserPage, rev: bigint): LivePageRecord => {
    const rec = records.get(nextPage.id)!
    rec.page = nextPage
    rec.serverRevision = rev
    return rec
  }

  const nav = new BrowserPageNavigationClient({
    isConnected: () => true,
    records,
    rpc: () => rpc,
    ensureNodeStream: () => {},
    upsertPageFromServer: (p, r) => upsertPageFromServer(p, r),
    disposeBitmap: () => {},
    toastError: (msg) => toasted.push(msg),
    emit: () => {},
  })

  // 1. open("") failure marks empty tab as crashed!
  const blankTab = nav.open("c1", { url: "" })
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(records.get(blankTab.id)?.page.crashed, true)

  // 2. Healthy open, then navigate failure marks crashed (never fake progress: 1, crashed: false)
  failOpen = false
  const liveTab = nav.open("c1", { url: "https://vantaloom.dev" })
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(records.get(liveTab.id)?.page.crashed, false)

  nav.navigate(liveTab.id, "https://broken.invalid")
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(records.get(liveTab.id)?.page.crashed, true)
  assert.equal(records.get(liveTab.id)?.page.loading, false)

  // Reset crashed flag to test moveToNode
  records.get(liveTab.id)!.page = {
    ...records.get(liveTab.id)!.page,
    url: "https://vantaloom.dev",
    crashed: false,
    nodeId: "local",
  }

  // 3. moveToNode when remote fails -> does NOT close oldNode and rolls back to "local"!
  callOrder.length = 0
  nav.moveToNode(liveTab.id, "remote-mac")
  await new Promise((r) => setTimeout(r, 10))
  assert.deepEqual(callOrder, ["open:remote-mac"])
  assert.equal(records.get(liveTab.id)?.page.nodeId, "local")

  // 4. moveToNode when remote succeeds -> opens remote-mac FIRST, THEN closes local!
  callOrder.length = 0
  failMoveTarget = false
  nav.moveToNode(liveTab.id, "remote-mac")
  await new Promise((r) => setTimeout(r, 10))
  assert.deepEqual(callOrder, ["open:remote-mac", "close:local"])
  assert.equal(records.get(liveTab.id)?.page.nodeId, "remote-mac")
  assert.ok(toasted.length >= 3)
})

test("BrowserLeaseShareSettingsClient: routes share/revokeShare to target nodeId and rolls back failed mutations", async () => {
  const toasted: string[] = []
  const shareHeaders: Array<Record<string, string> | undefined> = []

  const records = new Map<string, LivePageRecord>()
  records.set("p-rem", {
    page: {
      id: "p-rem",
      nodeId: "remote-gpu",
      conversationId: "conv-rem",
      url: "https://github.com/org/repo",
      title: "Repo",
      loading: false,
      progress: 1,
      canGoBack: false,
      canGoForward: false,
      security: "secure",
      zoom: 1,
      control: "agent",
      agentName: "Coder",
      agentBusy: true,
      profile: "isolated",
      crashed: false,
      popups: [],
    },
    serverRevision: 1n,
    createdRemote: true,
    tabAnnounced: true,
    openReady: Promise.resolve(),
    pendingLocalNavUrl: null,
    frame: null,
    bitmap: null,
    decodeSeq: 0n,
    frameListeners: new Set(),
    eventListeners: new Set(),
    viewport: { width: 800, height: 600, dpr: 1 },
    visible: true,
    viewportError: "",
  })

  const rpc = {
    async grantBrowserShare(_req: unknown, opts?: { headers?: Record<string, string> }) {
      shareHeaders.push(opts?.headers)
      return {
        shares: [
          {
            id: "sh-1",
            conversationId: "conv-rem",
            site: "github.com",
            grantedAtUnixMs: 1000n,
            via: "user",
          },
        ],
      }
    },
    async revokeBrowserShare(_req: unknown, opts?: { headers?: Record<string, string> }) {
      shareHeaders.push(opts?.headers)
      throw new Error("revoke network error")
    },
    async updateBrowserLease() {
      throw new Error("lease error")
    },
    async updateBrowserSettings() {
      throw new Error("settings error")
    },
    async cancelBrowserDownload() {
      throw new Error("cancel download error")
    },
  } as unknown as BrowserRpcClient

  const client = new BrowserLeaseShareSettingsClient({
    isConnected: () => true,
    records,
    rpc: () => rpc,
    conversationNodeId: () => "remote-gpu",
    upsertPageFromServer: (p) => records.get(p.id)!,
    toastError: (msg) => toasted.push(msg),
    emit: () => {},
  })

  // share routes to remote-gpu
  client.share("conv-rem", "github.com")
  await new Promise((r) => setTimeout(r, 10))
  assert.deepEqual(shareHeaders[0], { "X-Vantaloom-Node-Id": "remote-gpu" })
  assert.equal(client.shares("conv-rem").length, 1)

  // revokeShare routes to remote-gpu and rolls back on failure
  client.revokeShare("sh-1")
  assert.equal(client.shares("conv-rem").length, 0)
  await new Promise((r) => setTimeout(r, 10))
  assert.deepEqual(shareHeaders[1], { "X-Vantaloom-Node-Id": "remote-gpu" })
  assert.equal(client.shares("conv-rem").length, 1)

  // takeOver rolls back to "agent" on failure
  client.takeOver("p-rem")
  assert.equal(records.get("p-rem")!.page.control, "human")
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(records.get("p-rem")!.page.control, "agent")

  // updateSettings rolls back on failure
  client.updateSettings({ searchEngine: "google" })
  assert.equal(client.settings().searchEngine, "google")
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(client.settings().searchEngine, "bing")

  // cancelDownload rolls back to "progress" on failure
  client.upsertDownload({
    id: "dl-1",
    pageId: "p-rem",
    conversationId: "conv-rem",
    nodeId: "remote-gpu",
    fileName: "archive.zip",
    received: 50,
    total: 100,
    state: "progress",
    path: "/tmp/archive.zip",
  })
  assert.equal(client.downloads("conv-rem")[0]!.state, "progress")
  client.cancelDownload("dl-1")
  assert.equal(client.downloads("conv-rem")[0]!.state, "canceled")
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(client.downloads("conv-rem")[0]!.state, "progress")
  assert.equal(toasted.length, 4)
})
