import { create } from "@bufbuild/protobuf"
import type { WorkbenchTransport } from "@vantaloom/workbench-kernel"
import {
  BrowserControlOwner,
  BrowserCrashKind,
  type BrowserDownloadInfo,
  BrowserDownloadStatus,
  type BrowserEphemeralEvent,
  type BrowserKernelInfo,
  BrowserKernelPhase,
  BrowserKernelSource,
  type BrowserPageInfo,
  type BrowserPopupItem,
  BrowserPopupKind,
  BrowserProfileMode,
  BrowserSecurityLevel,
  BrowserService as BrowserRpcService,
  type BrowserSettingsInfo,
  type BrowserShareInfo,
  CommandMetaSchema,
  NodeTargetSchema,
  QosTier,
} from "@vantaloom/contracts"

import { t } from "@vantaloom/plugin-sdk/shared/i18n"

import type {
  BrowserAgentAction,
  BrowserControl,
  BrowserDownload,
  BrowserKernel,
  BrowserNode,
  BrowserPage,
  BrowserPageEvent,
  BrowserPopup,
  BrowserProfile,
  BrowserSecurity,
  BrowserSettings,
  BrowserShare,
} from "../api"
import { NS } from "../i18n"
import { BUILTIN_SEARCH_ENGINES } from "../url-helpers"
import {
  createInitialBrowserPage,
  createLivePageRecord,
  findRecordByServerPageId,
  type LivePageRecord,
  mapServerPageForNode,
  qualifyFrontendPageId,
  resolveFrontendPageIdForUpsert,
  serverPageIdOf,
  upsertPageRecordFromServer,
} from "./page-record"

export {
  createInitialBrowserPage,
  createLivePageRecord,
  findRecordByServerPageId,
  type LivePageRecord,
  mapServerPageForNode,
  qualifyFrontendPageId,
  resolveFrontendPageIdForUpsert,
  serverPageIdOf,
  upsertPageRecordFromServer,
}

export function createBrowserRpcClient(transport: WorkbenchTransport) {
  return transport.client(BrowserRpcService)
}
export type BrowserRpcClient = ReturnType<typeof createBrowserRpcClient>
export type AgentNotifier = (conversationId: string, subject: string, body: string) => void

export const UNKNOWN_KERNEL: BrowserKernel = Object.freeze({ state: "unknown" })
export const OFFLINE_KERNEL: BrowserKernel = Object.freeze({ state: "offline" })
export const LOCAL_NODE: BrowserNode = {
  id: "local",
  get name() {
    return t(NS, "node.local")
  },
  local: true,
  online: true,
}
export const DEFAULT_SETTINGS: BrowserSettings = Object.freeze({
  searchEngine: "bing",
  customEngines: Object.freeze([]),
})

export function nodeHeaders(nodeId: string, qos?: QosTier): Record<string, string> | undefined {
  const hdr: Record<string, string> = {}
  if (nodeId && nodeId !== "local") {
    hdr["X-Vantaloom-Node-Id"] = nodeId
  }
  if (qos !== undefined && qos !== QosTier.UNSPECIFIED) {
    hdr["X-Vantaloom-Qos-Tier"] = String(qos)
  }
  return Object.keys(hdr).length > 0 ? hdr : undefined
}

export function makeCmdMeta(qos: QosTier = QosTier.P1_CONTROL, nodeId = "local") {
  const id =
    typeof crypto !== "undefined" && typeof crypto.randomUUID === "function"
      ? crypto.randomUUID()
      : `brw-${Date.now().toString(36)}-${Math.random().toString(36).slice(2, 7)}`
  return create(CommandMetaSchema, {
    commandId: id,
    qos,
    targetNodeId: nodeId || "local",
    clientSentAtUnixMs: BigInt(Date.now()),
  })
}

export function makeTarget(nodeId = "local", _qos: QosTier = QosTier.P1_CONTROL) {
  return create(NodeTargetSchema, {
    nodeId: nodeId || "local",
  })
}

export function mapKernelSource(src: BrowserKernelSource): "system" | "downloaded" | "custom" {
  switch (src) {
    case BrowserKernelSource.DOWNLOADED:
      return "downloaded"
    case BrowserKernelSource.CUSTOM:
      return "custom"
    default:
      return "system"
  }
}

export function mapKernel(info?: BrowserKernelInfo): BrowserKernel {
  if (!info) return UNKNOWN_KERNEL
  switch (info.phase) {
    case BrowserKernelPhase.READY:
      return {
        state: "ready",
        product: info.product || "Chromium",
        // Never fabricate fake "134.0.0.0" version strings
        version: info.version || "",
        source: mapKernelSource(info.source),
      }
    case BrowserKernelPhase.STARTING:
      return {
        state: "starting",
        product: info.product || "Chromium",
      }
    case BrowserKernelPhase.DOWNLOADING:
      return {
        state: "downloading",
        product: info.product || "Chrome for Testing",
        version: info.version || "",
        received: Number(info.receivedBytes),
        total: Number(info.totalBytes),
        bytesPerSecond: Number(info.bytesPerSecond),
        source: info.downloadSource || "",
      }
    case BrowserKernelPhase.MISSING_LIBS:
      return {
        state: "missing-libs",
        libraries: [...info.missingLibraries],
        command: info.installCommand,
      }
    case BrowserKernelPhase.FAILED:
      return {
        state: "failed",
        message: info.errorMessage || t(NS, "error.kernelStartFailed"),
      }
    case BrowserKernelPhase.OFFLINE:
      return OFFLINE_KERNEL
    default:
      return UNKNOWN_KERNEL
  }
}

export function mapSecurity(sec: BrowserSecurityLevel): BrowserSecurity {
  switch (sec) {
    case BrowserSecurityLevel.SECURE:
      return "secure"
    case BrowserSecurityLevel.INSECURE:
      return "insecure"
    case BrowserSecurityLevel.LOCAL:
      return "local"
    default:
      return "internal"
  }
}

export function mapControl(ctrl: BrowserControlOwner): BrowserControl {
  switch (ctrl) {
    case BrowserControlOwner.AGENT:
      return "agent"
    case BrowserControlOwner.HUMAN:
      return "human"
    default:
      return "idle"
  }
}

export function mapProfile(prof: BrowserProfileMode): BrowserProfile {
  return prof === BrowserProfileMode.ISOLATED ? "isolated" : "personal"
}

export function toProtoProfile(prof?: BrowserProfile): BrowserProfileMode {
  return prof === "isolated" ? BrowserProfileMode.ISOLATED : BrowserProfileMode.PERSONAL
}

export function mapPopup(item: BrowserPopupItem): BrowserPopup | null {
  switch (item.kind) {
    case BrowserPopupKind.DIALOG: {
      const dt = item.dialogType
      const type = dt === "confirm" || dt === "prompt" || dt === "beforeunload" ? dt : "alert"
      return {
        id: item.id,
        kind: "dialog",
        type,
        origin: item.origin || t(NS, "popup.defaultOrigin"),
        message: item.message,
        defaultValue: item.defaultValue || undefined,
      }
    }
    case BrowserPopupKind.PERMISSION: {
      const p = item.permission
      const perm =
        p === "geolocation" || p === "camera" || p === "microphone" || p === "clipboard" ? p : "notifications"
      return {
        id: item.id,
        kind: "permission",
        origin: item.origin || t(NS, "popup.defaultOrigin"),
        permission: perm,
      }
    }
    case BrowserPopupKind.SELECT:
      return {
        id: item.id,
        kind: "select",
        rect: {
          x: item.rect?.x ?? 0,
          y: item.rect?.y ?? 0,
          width: item.rect?.width ?? 120,
          height: item.rect?.height ?? 28,
        },
        options: item.options.map((o) => ({
          label: o.label,
          disabled: o.disabled || undefined,
          isGroup: o.isGroup || undefined,
        })),
        selectedIndex: item.selectedIndex,
        multiple: item.multiple || undefined,
        selectedIndices: item.selectedIndices.length ? [...item.selectedIndices] : undefined,
      }
    case BrowserPopupKind.FILE_CHOOSER:
      return {
        id: item.id,
        kind: "file-chooser",
        origin: item.origin || t(NS, "popup.defaultOrigin"),
        multiple: item.multiple,
        accept: item.accept || undefined,
      }
    case BrowserPopupKind.DATE_TIME: {
      const it = item.inputType
      const inputType =
        it === "time" || it === "datetime-local" || it === "month" || it === "week" ? it : "date"
      return {
        id: item.id,
        kind: "date-time",
        rect: {
          x: item.rect?.x ?? 0,
          y: item.rect?.y ?? 0,
          width: item.rect?.width ?? 160,
          height: item.rect?.height ?? 28,
        },
        inputType,
        currentValue: item.currentValue,
        minValue: item.minValue || undefined,
        maxValue: item.maxValue || undefined,
        stepValue: item.stepValue || undefined,
      }
    }
    case BrowserPopupKind.COLOR:
      return {
        id: item.id,
        kind: "color",
        rect: {
          x: item.rect?.x ?? 0,
          y: item.rect?.y ?? 0,
          width: item.rect?.width ?? 48,
          height: item.rect?.height ?? 28,
        },
        currentValue: /^#[0-9a-fA-F]{6}$/.test(item.currentValue) ? item.currentValue.toLowerCase() : "#000000",
      }
    default:
      return null
  }
}

export function mapPageInfo(info: BrowserPageInfo, nodeIdOverride: string): BrowserPage {
  const popups: BrowserPopup[] = []
  for (const p of info.popups) {
    const mapped = mapPopup(p)
    if (mapped) popups.push(mapped)
  }
  return {
    id: info.id,
    nodeId: nodeIdOverride || info.nodeId || "local",
    conversationId: info.conversationId,
    url: info.url,
    title: info.title,
    favicon: info.favicon || undefined,
    loading: info.loading,
    progress: info.progress,
    canGoBack: info.canGoBack,
    canGoForward: info.canGoForward,
    security: mapSecurity(info.security),
    zoom: info.zoom || 1,
    control: mapControl(info.control),
    agentName: info.agentName || undefined,
    agentBusy: info.agentBusy,
    profile: mapProfile(info.profile),
    crashed: info.crashed,
    crashReason:
      info.crashReason === BrowserCrashKind.BROWSER
        ? "browser"
        : info.crashReason === BrowserCrashKind.PAGE
          ? "page"
          : undefined,
    openerId: info.openerId || undefined,
    popups,
  }
}

export function mapDownload(dl: BrowserDownloadInfo, nodeIdOverride: string): BrowserDownload {
  let state: BrowserDownload["state"] = "progress"
  switch (dl.status) {
    case BrowserDownloadStatus.DONE:
      state = "done"
      break
    case BrowserDownloadStatus.CANCELED:
      state = "canceled"
      break
    case BrowserDownloadStatus.FAILED:
      state = "failed"
      break
  }
  return {
    id: dl.id,
    pageId: dl.pageId,
    conversationId: dl.conversationId,
    nodeId: nodeIdOverride || dl.nodeId || "local",
    fileName: dl.fileName,
    received: Number(dl.receivedBytes),
    total: Number(dl.totalBytes),
    state,
    path: dl.path,
  }
}

export function mapShare(sh: BrowserShareInfo): BrowserShare {
  return {
    id: sh.id,
    conversationId: sh.conversationId,
    site: sh.site,
    grantedAt: Number(sh.grantedAtUnixMs),
    via: sh.via === "agent" ? "agent" : "user",
  }
}

export function mapSettings(st?: BrowserSettingsInfo): BrowserSettings {
  if (!st) return DEFAULT_SETTINGS
  const customEngines = st.customEngines.map((ce) => ({
    id: ce.id,
    name: ce.name,
    url: ce.url,
  }))
  const all = [...BUILTIN_SEARCH_ENGINES, ...customEngines]
  const searchEngine = all.some((e) => e.id === st.searchEngine) ? st.searchEngine : "bing"
  return { searchEngine, customEngines }
}

export function mapAgentActionType(raw: string): BrowserAgentAction["type"] {
  if (raw === "click" || raw === "type" || raw === "scroll" || raw === "key" || raw === "select") {
    return raw
  }
  return "move"
}

export function mapEphemeralEvent(ep: BrowserEphemeralEvent): BrowserPageEvent | null {
  switch (ep.eventType) {
    case "cursor":
      return { type: "cursor", cursor: ep.cursor || "default" }
    case "hover-link":
      return { type: "hover-link", url: ep.hoverUrl }
    case "caret":
      return {
        type: "caret",
        rect:
          ep.hasCaret && ep.caretRect
            ? {
                x: ep.caretRect.x,
                y: ep.caretRect.y,
                width: ep.caretRect.width,
                height: ep.caretRect.height,
              }
            : undefined,
      }
    case "find":
      return {
        type: "find",
        query: ep.findQuery,
        active: ep.findActive,
        total: ep.findTotal,
        rects: ep.findRects.map((r) => ({
          x: r.x,
          y: r.y,
          width: r.width,
          height: r.height,
          active: r.active,
        })),
      }
    case "agent":
      if (!ep.agentAction) return null
      return {
        type: "agent",
        action: {
          id: ep.agentAction.id,
          type: mapAgentActionType(ep.agentAction.actionType),
          x: ep.agentAction.x,
          y: ep.agentAction.y,
          label: ep.agentAction.label || undefined,
          bbox: ep.agentAction.bbox
            ? {
                x: ep.agentAction.bbox.x,
                y: ep.agentAction.bbox.y,
                width: ep.agentAction.bbox.width,
                height: ep.agentAction.bbox.height,
              }
            : undefined,
        },
      }
    default:
      return null
  }
}
