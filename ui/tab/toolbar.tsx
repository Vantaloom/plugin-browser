// 浏览器标签的顶栏（标签页规范 §12 的那条 40px，这一类的「名字」就是地址栏）：
//   后退 · 前进 · 刷新 / 停止 | 地址栏（安全图标、网址、缩放、机器）| 下载（有下载才出现）| 「…」（含底部实时传输统计）。

import * as React from "react"
import {
  ArrowLeftIcon,
  ArrowRightIcon,
  BotIcon,
  CopyIcon,
  DownloadIcon,
  ExternalLinkIcon,
  FileArchiveIcon,
  HandIcon,
  LinkIcon,
  MessageSquareQuoteIcon,
  MonitorIcon,
  MoreHorizontalIcon,
  PlusIcon,
  RotateCwIcon,
  SearchIcon,
  Settings2Icon,
  XIcon,
  ZoomInIcon,
} from "lucide-react"

import {
  ContextMenu,
  ContextMenuContent,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "@vantaloom/ui/components/context-menu"
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuItem,
  DropdownMenuSeparator,
  DropdownMenuSub,
  DropdownMenuSubContent,
  DropdownMenuTrigger,
} from "@vantaloom/ui/components/dropdown-menu"
import { toast } from "@vantaloom/ui/components/sonner"
import { copyTextToClipboard } from "@vantaloom/ui/lib/clipboard"
import { cn } from "@vantaloom/ui/lib/utils"

import {
  type BrowserDownload,
  type BrowserNode,
  type BrowserPage,
  type BrowserSessionsService,
  type BrowserTransportStats,
  useBrowserSessions,
  useBrowserValue,
} from "../sessions/api"
import { t, useT } from "@vantaloom/plugin-sdk/shared/i18n"
import { Menu, MENU_CONTENT_CLASS, type MenuChoiceOption } from "@vantaloom/plugin-sdk/shared/menu"
import { TabHeader, TabHeaderButton } from "@vantaloom/plugin-sdk/shared/tab-header"

import { AddressBar } from "./address-bar"
import { NS } from "./i18n"

export { AddressBar }

const ZOOM_STEPS = [0.5, 0.67, 0.75, 0.8, 0.9, 1, 1.1, 1.25, 1.5, 1.75, 2] as const
export const ZOOM_OPTIONS: MenuChoiceOption[] = ZOOM_STEPS.map((zoom) => ({
  value: String(zoom),
  label: `${Math.round(zoom * 100)}%`,
}))

/** 下一档 / 上一档缩放。 */
export function stepZoom(zoom: number, step: number): number {
  const index = ZOOM_STEPS.findIndex((value) => Math.abs(value - zoom) < 0.01)
  const base = index >= 0 ? index : ZOOM_STEPS.findIndex((value) => value > zoom)
  return ZOOM_STEPS[Math.min(ZOOM_STEPS.length - 1, Math.max(0, (base < 0 ? ZOOM_STEPS.length - 1 : base) + step))]!
}

const KB = 1024
const MB = 1024 * 1024
const selectNodes = (service: BrowserSessionsService) => service.nodes()

function formatTransferRate(stats: BrowserTransportStats, restingLabel: string, waitingLabel: string): string {
  if (!stats.hasReceivedFrame) return waitingLabel
  if (stats.bytesPerSecond <= 0) {
    return stats.lastMimeType === "image/png" ? restingLabel : "0 B/s"
  }
  if (stats.bytesPerSecond >= MB) return `${(stats.bytesPerSecond / MB).toFixed(1)} MB/s`
  if (stats.bytesPerSecond >= KB) return `${Math.round(stats.bytesPerSecond / KB)} KB/s`
  return `${stats.bytesPerSecond} B/s`
}

/* -------------------------------------------------------------------------- */
/* 下载                                                                          */
/* -------------------------------------------------------------------------- */

function downloadValue(download: BrowserDownload): string {
  if (download.state === "done") return t(NS, "download.done")
  if (download.state === "canceled") return t(NS, "download.cancelled")
  if (download.state === "failed") return t(NS, "download.failed")
  return download.total ? `${Math.round((download.received / download.total) * 100)}%` : `${Math.round(download.received / MB)} MB`
}

function DownloadsButton({ conversationId, nodes }: { conversationId: string; nodes: readonly BrowserNode[] }) {
  const _t = useT(NS)
  const service = useBrowserSessions()
  const downloads = useBrowserValue(React.useCallback((s: BrowserSessionsService) => s.downloads(conversationId), [conversationId]))
  if (!downloads.length) return null
  const running = downloads.filter((item) => item.state === "progress")
  const progress = running.length
    ? running.reduce((sum, item) => sum + (item.total ? item.received / item.total : 0), 0) / running.length
    : 1
  return (
    <DropdownMenu>
      <DropdownMenuTrigger asChild>
        <TabHeaderButton label={running.length ? _t("download.inProgress", { count: running.length }) : _t("download.title")} className="relative">
          <DownloadIcon className={cn(running.length && "text-info-ink")} />
          {running.length ? (
            <span aria-hidden className="absolute inset-x-1.5 bottom-1 h-0.5 overflow-hidden rounded-full bg-muted">
              <span className="block h-full bg-info transition-[width] duration-250" style={{ width: `${Math.round(progress * 100)}%` }} />
            </span>
          ) : null}
        </TabHeaderButton>
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className={MENU_CONTENT_CLASS}>
        <Menu.SectionLabel>{_t("download.title")}</Menu.SectionLabel>
        {downloads.map((download) => {
          const node = nodes.find((item) => item.id === download.nodeId)
          return (
            <DropdownMenuSub key={download.id}>
              <Menu.SubTrigger
                icon={FileArchiveIcon}
                label={download.fileName}
                value={downloadValue(download)}
                accent={download.state === "progress"}
                title={`${download.path}${node && !node.local ? _t("download.onNode", { node: node.name }) : ""}`}
              />
              <DropdownMenuSubContent className={MENU_CONTENT_CLASS}>
                <DropdownMenuItem
                  onSelect={() =>
                    void copyTextToClipboard(download.path).then((ok) => (ok ? toast(_t("copy.copiedPath")) : toast.error(_t("copy.failed"))))
                  }
                >
                  <CopyIcon />
                  {_t("copy.path")}
                </DropdownMenuItem>
                {download.state === "progress" ? (
                  <DropdownMenuItem variant="destructive" onSelect={() => service.cancelDownload(download.id)}>
                    <XIcon />
                    {_t("download.cancel")}
                  </DropdownMenuItem>
                ) : null}
              </DropdownMenuSubContent>
            </DropdownMenuSub>
          )
        })}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

/* -------------------------------------------------------------------------- */
/* 顶栏                                                                          */
/* -------------------------------------------------------------------------- */

export interface ToolbarActions {
  navigate: (url: string) => void
  openInNewTab: (url: string) => void
  newTab: () => void
  switchTo: (pageId: string) => void
  find: () => void
  quote: (url: string) => void
  openExternal: (url: string) => void
  openSettings: () => void
}

export function BrowserToolbar({
  page,
  addressRef,
  actions,
}: {
  page: BrowserPage
  addressRef: React.RefObject<HTMLInputElement | null>
  actions: ToolbarActions
}) {
  const _t = useT(NS)
  const service = useBrowserSessions()
  const nodes = useBrowserValue(selectNodes)
  const node = nodes.find((item) => item.id === page.nodeId)
  const [moreOpen, setMoreOpen] = React.useState(false)
  const [stats, setStats] = React.useState<BrowserTransportStats>(() => service.transportStats(page.id))

  const hasLiveTarget = Boolean(page.url || page.loading || page.openerId)
  React.useEffect(() => {
    if (!moreOpen || !hasLiveTarget) return
    const refresh = () => setStats(service.transportStats(page.id))
    refresh()
    const timer = window.setInterval(refresh, 500)
    return () => window.clearInterval(timer)
  }, [moreOpen, hasLiveTarget, page.id, service])

  const nodeOptions: MenuChoiceOption[] = nodes.map((item) => ({
    value: item.id,
    label: item.name,
    icon: MonitorIcon,
    disabled: !item.online,
    title: item.online ? undefined : _t("screen.offline"),
  }))

  const toolbarMenuContent = (
    <ContextMenuContent menuTarget={{ kind: "browser.toolbar", id: page.id }} className="min-w-44">
      <ContextMenuItem disabled={!page.canGoBack} onSelect={() => service.back(page.id)}>
        <ArrowLeftIcon />
        {_t("nav.back")}
      </ContextMenuItem>
      <ContextMenuItem disabled={!page.canGoForward} onSelect={() => service.forward(page.id)}>
        <ArrowRightIcon />
        {_t("nav.forward")}
      </ContextMenuItem>
      <ContextMenuItem disabled={!page.url} onSelect={() => (page.loading ? service.stop(page.id) : service.reload(page.id))}>
        {page.loading ? <XIcon /> : <RotateCwIcon />}
        {page.loading ? _t("nav.stop") : _t("action.reload")}
      </ContextMenuItem>
      <ContextMenuSeparator />
      <ContextMenuItem
        disabled={!page.url}
        onSelect={() => void copyTextToClipboard(page.url).then((ok) => (ok ? toast(_t("copy.copiedUrl")) : toast.error(_t("copy.failed"))))}
      >
        <LinkIcon />
        {_t("copy.url")}
      </ContextMenuItem>
      <ContextMenuItem disabled={!page.url} onSelect={() => actions.quote(page.url)}>
        <MessageSquareQuoteIcon />
        {_t("action.quoteInChat")}
      </ContextMenuItem>
      <ContextMenuSeparator />
      <ContextMenuItem onSelect={actions.newTab}>
        <PlusIcon />
        {_t("action.newTab")}
      </ContextMenuItem>
    </ContextMenuContent>
  )

  return (
    <TabHeader>
      <ContextMenu>
        <ContextMenuTrigger asChild>
          <div className="flex shrink-0 items-center gap-1">
            <TabHeaderButton label={_t("nav.backHint")} disabled={!page.canGoBack} onClick={() => service.back(page.id)}>
              <ArrowLeftIcon />
            </TabHeaderButton>
            <TabHeaderButton label={_t("nav.forwardHint")} disabled={!page.canGoForward} onClick={() => service.forward(page.id)}>
              <ArrowRightIcon />
            </TabHeaderButton>
            {page.loading ? (
              <TabHeaderButton label={_t("nav.stopHint")} onClick={() => service.stop(page.id)}>
                <XIcon />
              </TabHeaderButton>
            ) : (
              <TabHeaderButton label={_t("nav.reloadHint")} disabled={!page.url} onClick={() => service.reload(page.id)}>
                <RotateCwIcon />
              </TabHeaderButton>
            )}
          </div>
        </ContextMenuTrigger>
        {toolbarMenuContent}
      </ContextMenu>
      <AddressBar
        page={page}
        node={node}
        inputRef={addressRef}
        onNavigate={actions.navigate}
        onOpenInNewTab={actions.openInNewTab}
        onSwitchTo={actions.switchTo}
      />
      <ContextMenu>
        <ContextMenuTrigger asChild>
          <div className="flex shrink-0 items-center gap-1">
            <DownloadsButton conversationId={page.conversationId} nodes={nodes} />
            <DropdownMenu open={moreOpen} onOpenChange={setMoreOpen}>
              <DropdownMenuTrigger asChild>
                <TabHeaderButton label={_t("toolbar.more")}>
                  <MoreHorizontalIcon />
                </TabHeaderButton>
              </DropdownMenuTrigger>
              <DropdownMenuContent align="end" className={MENU_CONTENT_CLASS}>
                <DropdownMenuItem onSelect={actions.newTab}>
                  <PlusIcon />
                  {_t("action.newTab")}
                </DropdownMenuItem>
                <DropdownMenuItem disabled={!page.url} onSelect={actions.find}>
                  <SearchIcon />
                  {_t("find.placeholder")}
                </DropdownMenuItem>
                <Menu.ChoiceSub
                  icon={ZoomInIcon}
                  label={_t("toolbar.zoom")}
                  options={ZOOM_OPTIONS}
                  value={String(ZOOM_STEPS.find((zoom) => Math.abs(zoom - page.zoom) < 0.01) ?? 1)}
                  defaultValue="1"
                  onChange={(value) => service.setZoom(page.id, Number(value))}
                />
                <Menu.ChoiceSub
                  icon={MonitorIcon}
                  label={_t("toolbar.whichMachine")}
                  title={_t("toolbar.switchMachineDesc")}
                  options={nodeOptions}
                  value={page.nodeId}
                  defaultValue="local"
                  onChange={(nodeId) => service.moveToNode(page.id, nodeId)}
                />
                <DropdownMenuSeparator />
                <DropdownMenuItem
                  disabled={!page.url}
                  onSelect={() => void copyTextToClipboard(page.url).then((ok) => (ok ? toast(_t("copy.copiedUrl")) : toast.error(_t("copy.failed"))))}
                >
                  <LinkIcon />
                  {_t("copy.url")}
                </DropdownMenuItem>
                <DropdownMenuItem disabled={!page.url} onSelect={() => actions.quote(page.url)}>
                  <MessageSquareQuoteIcon />
                  {_t("action.quoteInChat")}
                </DropdownMenuItem>
                <DropdownMenuItem disabled={!page.url} onSelect={() => actions.openExternal(page.url)}>
                  <ExternalLinkIcon />
                  {_t("action.openInSystemBrowser")}
                </DropdownMenuItem>
                {page.control !== "idle" ? (
                  <>
                    <DropdownMenuSeparator />
                    {page.control === "agent" ? (
                      <DropdownMenuItem onSelect={() => service.takeOver(page.id)}>
                        <HandIcon />
                        {_t("takeover.takeOver")}
                      </DropdownMenuItem>
                    ) : (
                      <DropdownMenuItem onSelect={() => service.handBack(page.id)}>
                        <BotIcon />
                        {_t("takeover.handBack")}
                      </DropdownMenuItem>
                    )}
                    <DropdownMenuItem onSelect={() => service.release(page.id)}>
                      <XIcon />
                      {_t("takeover.cancelAgent")}
                    </DropdownMenuItem>
                  </>
                ) : null}
                <DropdownMenuSeparator />
                <DropdownMenuItem onSelect={actions.openSettings}>
                  <Settings2Icon />
                  {_t("settings.title")}
                </DropdownMenuItem>
                {hasLiveTarget ? (
                  <dl className="vtl-browser-stats">
                    <div>
                      <dt>{_t("stats.transferRate")}</dt>
                      <dd>{formatTransferRate(stats, _t("stats.restingLossless"), _t("stats.waitingFrame"))}</dd>
                    </div>
                    <div>
                      <dt>{_t("stats.fps")}</dt>
                      <dd>{stats.hasReceivedFrame ? `${stats.fps} fps` : "—"}</dd>
                    </div>
                    <div>
                      <dt>{_t("stats.dropRate")}</dt>
                      <dd>
                        {stats.hasReceivedFrame
                          ? `${stats.dropRatePercent.toFixed(1)}%${stats.rttMs !== null ? ` · ${stats.rttMs} ms` : ""}`
                          : "—"}
                      </dd>
                    </div>
                  </dl>
                ) : null}
              </DropdownMenuContent>
            </DropdownMenu>
          </div>
        </ContextMenuTrigger>
        {toolbarMenuContent}
      </ContextMenu>
    </TabHeader>
  )
}
