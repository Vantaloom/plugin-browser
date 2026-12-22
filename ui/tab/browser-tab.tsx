// 浏览器标签：一个标签一个网页（我们的标签就是浏览器的标签，不在 Chromium 里管标签）。
// 顶栏（toolbar.tsx）+ 视口（viewport.tsx，画面与我们画的那几层）；还没开网址时是新标签页，那台机器的内核没好时是
// 准备内核的那一屏，网页崩了是崩溃那一屏（screens.tsx）。

import * as React from "react"

import { type TabInstance, type TabRenderProps, useTabsLayout, useWorkbench } from "@vantaloom/workbench-kernel"

import {
  type BrowserKernel,
  type BrowserPage,
  type BrowserSessionsService,
  useBrowserPage,
  useBrowserSessions,
  useBrowserValue,
} from "../sessions/api"
import { CONVERSATION_EVENTS } from "@vantaloom/plugin-sdk/plugins/conversation/extension-points"
import { SETTINGS_DIALOG_IDS, SETTINGS_EVENTS } from "@vantaloom/plugin-sdk/plugins/settings/extension-points"
import { PanelLoadingState } from "@vantaloom/plugin-sdk/shared/loading-state"
import { TabHeader, TabHeaderTitle } from "@vantaloom/plugin-sdk/shared/tab-header"

import { CrashScreen, KernelScreen, LoadingBar, NewTabScreen } from "./screens"
import {
  claimTabOwner,
  getCreatingPageId,
  getTabOwner,
  pageIdOf,
  releaseTab,
  resetBrowserTabOwners,
  setCreatingPageId,
  shouldSpawnTabPage,
} from "./tab-page-sync"
import { BrowserToolbar, stepZoom } from "./toolbar"
import { BrowserViewport } from "./viewport"
import { useT } from "@vantaloom/plugin-sdk/shared/i18n"
import { NS } from "./i18n"

export { pageIdOf, releaseTab, resetBrowserTabOwners }

/* -------------------------------------------------------------------------- */
/* 标签 ↔ 网页                                                                    */
/* -------------------------------------------------------------------------- */

/** 这张标签的网页：仅在全新无 pageId 标签或复制标签页时才新建网页；后端已关闭的网页绝不退化成空白起始页。 */
function useTabPage(tab: TabInstance, groupId: string): BrowserPage | undefined {
  const ctx = useWorkbench()
  const service = useBrowserSessions()
  const wanted = pageIdOf(tab)
  const page = useBrowserPage(wanted)
  const owner = wanted ? getTabOwner(wanted) : undefined
  const usable = Boolean(page && (!owner || owner === tab.id))

  React.useEffect(() => {
    if (usable && wanted) {
      claimTabOwner(wanted, tab.id)
      return
    }
    if (
      !shouldSpawnTabPage({
        wanted,
        hasPage: Boolean(page),
        ownerTabId: owner,
        tabId: tab.id,
      })
    ) {
      return
    }
    let id = getCreatingPageId(tab.id)
    if (!id || !service.get(id)) {
      const like = wanted ? service.get(wanted) : undefined
      const url = like?.url || (typeof tab.params?.url === "string" ? tab.params.url : undefined)
      const nodeId = like?.nodeId ?? (typeof tab.params?.nodeId === "string" ? tab.params.nodeId : undefined)
      id = service.open(groupId, { url, nodeId }).id
    }
    setCreatingPageId(tab.id, id)
    ctx.tabs.update(groupId, tab.id, { params: { pageId: id } })
  }, [ctx, service, groupId, owner, page, tab.id, tab.params, usable, wanted])

  return usable ? page : undefined
}

/* -------------------------------------------------------------------------- */
/* 标签                                                                          */
/* -------------------------------------------------------------------------- */

const UNKNOWN: BrowserKernel = { state: "unknown" }
const selectNodes = (service: BrowserSessionsService) => service.nodes()

export function BrowserTabView({ tab, groupId, active }: TabRenderProps) {
  const _t = useT(NS)
  const ctx = useWorkbench()
  const layout = useTabsLayout()
  const service = useBrowserSessions()
  const page = useTabPage(tab, groupId)
  const nodes = useBrowserValue(selectNodes)
  const kernel = useBrowserValue(
    React.useCallback((s: BrowserSessionsService) => (page ? s.kernel(page.nodeId) : UNKNOWN), [page])
  )
  const addressRef = React.useRef<HTMLInputElement>(null)
  const [findOpen, setFindOpen] = React.useState(false)

  // 标签条的标题 / 图标由服务现取，但它只在标签变了时重画：标题、图标、载入状态变了推它一下。
  const stripKey = page ? `${page.title}|${page.favicon ?? ""}|${page.loading}|${page.url}|${page.control}` : ""
  React.useEffect(() => {
    if (stripKey) ctx.tabs.update(groupId, tab.id, {})
    // eslint-disable-next-line react-hooks/exhaustive-deps -- 只在这几样变了时推
  }, [stripKey])

  // 新标签页（非网页弹窗）：光标放进地址栏。网页里 window.open("", "_blank") 开出的真实弹窗有 openerId，应直接画视口而非起始页。
  const hasLiveTarget = Boolean(page && (page.url || page.loading || page.openerId))
  const blank = Boolean(page && !hasLiveTarget)
  React.useEffect(() => {
    if (active && blank) addressRef.current?.focus()
  }, [active, blank])

  if (!page) {
    return (
      <div className="flex min-h-0 flex-1 flex-col">
        <TabHeader>
          <TabHeaderTitle>{_t("title")}</TabHeaderTitle>
        </TabHeader>
        <PanelLoadingState label={_t("title")} className="flex-1" />
      </div>
    )
  }

  const node = nodes.find((item) => item.id === page.nodeId)
  const openTab = (params: Record<string, unknown>, activate = true) =>
    ctx.tabs.open(groupId, "browser", { params, activate })
  const quote = (url: string) => {
    ctx.emit(CONVERSATION_EVENTS.insertIntoComposer, groupId, `${url} `)
    if (layout.maximized) ctx.tabs.setMaximized(false)
    else if (!layout.fits) ctx.tabs.setPeek(false)
  }
  const kernelReady = kernel.state === "ready"

  return (
    <div className="flex min-h-0 flex-1 flex-col">
      <BrowserToolbar
        page={page}
        addressRef={addressRef}
        actions={{
          navigate: (url) => service.navigate(page.id, url),
          openInNewTab: (url) => openTab({ url, nodeId: page.nodeId }),
          newTab: () => openTab({ nodeId: page.nodeId }),
          switchTo: (pageId) => {
            const target = ctx.tabs.getGroup(groupId).tabs.find((item) => item.kind === "browser" && pageIdOf(item) === pageId)
            if (target) ctx.tabs.activate(groupId, target.id)
          },
          find: () => setFindOpen(true),
          quote,
          openExternal: (url) => {
            const targetUrl = url || page.url
            try {
              const parsed = new URL(targetUrl)
              if ((parsed.protocol === "http:" || parsed.protocol === "https:") && typeof window !== "undefined") {
                window.open(parsed.href, "_blank", "noopener,noreferrer")
                ctx.shell.record("browser", `在系统浏览器中打开 ${parsed.href}`)
              }
            } catch {
              // Ignore non-http(s) or malformed URLs
            }
          },
          openSettings: () => ctx.emit(SETTINGS_EVENTS.open, SETTINGS_DIALOG_IDS.extensions, "browser"),
        }}
      />
      <div className="relative flex min-h-0 flex-1 flex-col">
        {hasLiveTarget && kernelReady && !page.crashed ? (
          <BrowserViewport
            page={page}
            active={active}
            findOpen={findOpen}
            setFindOpen={setFindOpen}
            nodeName={node && !node.local ? node.name : undefined}
            actions={{
              focusAddress: () => addressRef.current?.focus(),
              openInNewTab: (url) => openTab({ url, nodeId: page.nodeId }, false),
              quote,
              zoomBy: (step) => service.setZoom(page.id, stepZoom(page.zoom, step)),
              zoomReset: () => service.setZoom(page.id, 1),
            }}
          />
        ) : null}
        {blank ? (
          <NewTabScreen page={page} onOpen={(url) => service.navigate(page.id, url)} />
        ) : !kernelReady && node ? (
          <KernelScreen
            kernel={kernel}
            node={node}
            onRetry={() => service.prepareKernel(node.id)}
            onCancel={() => service.cancelKernelDownload(node.id)}
            onUseLocal={() => service.moveToNode(page.id, "local")}
          />
        ) : page.crashed ? (
          <CrashScreen
            browser={page.crashReason === "browser"}
            nodeName={node?.name ?? _t("machine.this")}
            onReload={() => service.reload(page.id)}
          />
        ) : null}
        {kernelReady ? <LoadingBar page={page} /> : null}
      </div>
    </div>
  )
}
