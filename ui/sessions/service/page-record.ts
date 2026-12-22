import type { BrowserPageInfo } from "@vantaloom/contracts"

import type { BrowserFrame, BrowserPage, BrowserPageEvent, BrowserProfile } from "../api"

export interface LivePageRecord {
  page: BrowserPage
  /** Raw page ID assigned/known by `page.nodeId`'s backend (may differ from frontend-qualified `page.id`). */
  serverPageId?: string
  serverRevision: bigint
  createdRemote: boolean
  /** 该网页是否已经在当前工作台窗口里对应到标签（本地主动 open 或已发过 browser/page-opened）。 */
  tabAnnounced: boolean
  openReady: Promise<void>
  pendingLocalNavUrl: string | null
  frame: BrowserFrame | null
  bitmap: ImageBitmap | null
  decodeSeq: bigint
  frameListeners: Set<(frame: BrowserFrame) => void>
  eventListeners: Set<(event: BrowserPageEvent) => void>
  viewport: { width: number; height: number; dpr: number }
  /** 上一次设置视口失败的原因（已经提示过）；成功后清空。 */
  viewportError: string
  visible: boolean
}

export function qualifyFrontendPageId(cleanNodeId: string, rawServerPageId: string): string {
  const node = cleanNodeId?.trim() || "local"
  if (node === "local" || !rawServerPageId) return rawServerPageId
  const prefix = `${node}:`
  return rawServerPageId.startsWith(prefix) ? rawServerPageId : `${prefix}${rawServerPageId}`
}

export function serverPageIdOf(rec: LivePageRecord, fallbackFrontendId: string): string {
  return rec.serverPageId || rec.page.id || fallbackFrontendId
}

export function findRecordByServerPageId(
  records: ReadonlyMap<string, LivePageRecord>,
  cleanNodeId: string,
  rawServerPageId: string
): { frontendId: string; record: LivePageRecord } | undefined {
  if (!rawServerPageId) return undefined
  const node = cleanNodeId?.trim() || "local"

  const qualified = qualifyFrontendPageId(node, rawServerPageId)
  const qRec = records.get(qualified)
  if (qRec && qRec.page.nodeId === node && serverPageIdOf(qRec, qualified) === rawServerPageId) {
    return { frontendId: qualified, record: qRec }
  }

  const bareRec = records.get(rawServerPageId)
  if (bareRec && bareRec.page.nodeId === node && serverPageIdOf(bareRec, rawServerPageId) === rawServerPageId) {
    return { frontendId: rawServerPageId, record: bareRec }
  }

  for (const [frontendId, rec] of records.entries()) {
    if (rec.page.nodeId === node && serverPageIdOf(rec, frontendId) === rawServerPageId) {
      return { frontendId, record: rec }
    }
  }
  return undefined
}

export function resolveFrontendPageIdForUpsert(
  records: ReadonlyMap<string, LivePageRecord>,
  cleanNodeId: string,
  rawServerPageId: string
): string {
  const existing = findRecordByServerPageId(records, cleanNodeId, rawServerPageId)
  if (existing) return existing.frontendId
  const node = cleanNodeId?.trim() || "local"
  const candidate = qualifyFrontendPageId(node, rawServerPageId)
  const collision = records.get(candidate)
  if (!collision || collision.page.nodeId === node) return candidate
  return `${node}:${rawServerPageId}`
}

export function createInitialBrowserPage(params: {
  id: string
  nodeId: string
  conversationId: string
  url: string
  profile: BrowserProfile
  openerId?: string
  crashed: boolean
}): BrowserPage {
  return {
    id: params.id,
    nodeId: params.nodeId,
    conversationId: params.conversationId,
    url: params.url,
    title: "",
    loading: !params.crashed && Boolean(params.url),
    progress: !params.crashed && params.url ? 0.08 : 0,
    canGoBack: false,
    canGoForward: false,
    security: "internal",
    zoom: 1,
    control: "idle",
    agentBusy: false,
    profile: params.profile,
    crashed: params.crashed,
    crashReason: params.crashed ? "browser" : undefined,
    openerId: params.openerId,
    popups: [],
  }
}

export function createLivePageRecord(
  page: BrowserPage,
  opts: {
    serverPageId?: string
    serverRevision: bigint
    createdRemote: boolean
    tabAnnounced: boolean
    pendingLocalNavUrl?: string | null
    visible: boolean
  }
): LivePageRecord {
  return {
    page,
    serverPageId: opts.serverPageId ?? page.id,
    serverRevision: opts.serverRevision,
    createdRemote: opts.createdRemote,
    tabAnnounced: opts.tabAnnounced,
    openReady: Promise.resolve(),
    pendingLocalNavUrl: opts.pendingLocalNavUrl ?? null,
    frame: null,
    bitmap: null,
    decodeSeq: 0n,
    frameListeners: new Set(),
    eventListeners: new Set(),
    viewport: {
      width: 800,
      height: 600,
      dpr: typeof window !== "undefined" ? window.devicePixelRatio || 1 : 1,
    },
    visible: opts.visible,
    viewportError: "",
  }
}

export function mapServerPageForNode(
  records: ReadonlyMap<string, LivePageRecord>,
  info: BrowserPageInfo,
  cleanNode: string,
  mapInfoFn: (info: BrowserPageInfo, nodeId: string) => BrowserPage
): { page: BrowserPage; rawServerId: string } {
  const rawServerId = info.id
  const frontendId = resolveFrontendPageIdForUpsert(records, cleanNode, rawServerId)
  const rawOpener = info.openerId || undefined
  const frontendOpener = rawOpener
    ? (findRecordByServerPageId(records, cleanNode, rawOpener)?.frontendId ??
      qualifyFrontendPageId(cleanNode, rawOpener))
    : undefined
  return {
    page: {
      ...mapInfoFn(info, cleanNode),
      id: frontendId,
      nodeId: cleanNode,
      openerId: frontendOpener,
    },
    rawServerId,
  }
}

export function upsertPageRecordFromServer(
  records: Map<string, LivePageRecord>,
  nextPage: BrowserPage,
  cleanNode: string,
  revision: bigint,
  rawServerPageId?: string
): LivePageRecord {
  const serverPageId = rawServerPageId || nextPage.id
  let targetId = nextPage.id
  let rec = records.get(targetId)
  if (rec && rec.page.nodeId !== cleanNode) {
    targetId = resolveFrontendPageIdForUpsert(records, cleanNode, serverPageId)
    rec = records.get(targetId)
  }
  const pageToStore =
    targetId === nextPage.id && nextPage.nodeId === cleanNode
      ? nextPage
      : { ...nextPage, id: targetId, nodeId: cleanNode }

  if (!rec) {
    rec = createLivePageRecord(pageToStore, {
      serverPageId,
      serverRevision: revision,
      createdRemote: true,
      tabAnnounced: false,
      visible: false,
    })
    records.set(targetId, rec)
    return rec
  }

  rec.createdRemote = true
  rec.serverPageId = serverPageId
  if (rec.page.nodeId === cleanNode) {
    if (revision > 0n && rec.serverRevision > 0n && revision < rec.serverRevision) return rec
    if (rec.pendingLocalNavUrl && !pageToStore.url) return rec
    if (pageToStore.url) rec.pendingLocalNavUrl = null
    if (revision > rec.serverRevision) rec.serverRevision = revision
  } else {
    rec.serverRevision = revision
  }
  rec.page = pageToStore
  return rec
}
