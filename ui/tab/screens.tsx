// 浏览器标签里整块盖住视口的几种状态（都是我们画的）：
//   · 新标签页（还没开网址）：常去的网站、在哪台机器上打开；
//   · 那台机器的浏览器内核还没好：正在下载（进度、速度、来源、取消）/ 正在启动 / 缺系统库（一键安装命令）/ 失败 / 机器离线；
//   · 网页崩溃了。
// 以及视口顶上那条载入进度线。

import * as React from "react"
import {
  CloudDownloadIcon,
  GlobeIcon,
  MonitorIcon,
  RotateCwIcon,
  TriangleAlertIcon,
  UnplugIcon,
  ZapOffIcon,
} from "lucide-react"

import { Button } from "@vantaloom/ui/components/button"
import { DropdownMenu, DropdownMenuContent, DropdownMenuTrigger } from "@vantaloom/ui/components/dropdown-menu"
import { cn } from "@vantaloom/ui/lib/utils"
import { Hint } from "@vantaloom/plugin-sdk/shared/hint"

import {
  type BrowserKernel,
  type BrowserNode,
  type BrowserPage,
  type BrowserSessionsService,
  useBrowserSessions,
  useBrowserValue,
} from "../sessions/api"
import { Menu, MENU_CONTENT_CLASS } from "@vantaloom/plugin-sdk/shared/menu"

import { CopyText, Favicon } from "./parts"
import { useT } from "@vantaloom/plugin-sdk/shared/i18n"
import { PanelLoadingState } from "@vantaloom/plugin-sdk/shared/loading-state"
import { NS } from "./i18n"

const MB = 1024 * 1024

function Screen({ children }: { children: React.ReactNode }) {
  return (
    <div className="absolute inset-0 z-10 grid place-items-center overflow-y-auto bg-background p-6">
      <div className="flex w-full max-w-md flex-col items-center text-center">{children}</div>
    </div>
  )
}

/** 载入进度线（视口顶上 2px）。 */
export function LoadingBar({ page }: { page: BrowserPage }) {
  return (
    <div aria-hidden className="pointer-events-none absolute inset-x-0 top-0 z-20 h-0.5 overflow-hidden">
      <div
        className={cn(
          "h-full bg-info transition-[width,opacity] ease-smooth-out",
          page.loading ? "opacity-100 duration-250" : "opacity-0 duration-400"
        )}
        style={{ width: `${Math.round((page.loading ? page.progress : 1) * 100)}%` }}
      />
    </div>
  )
}

export function KernelScreen({
  kernel,
  node,
  onRetry,
  onCancel,
  onUseLocal,
}: {
  kernel: BrowserKernel
  node: BrowserNode
  onRetry: () => void
  onCancel: () => void
  onUseLocal: () => void
}) {
  const _t = useT(NS)
  if (kernel.state === "downloading") {
    const percent = kernel.total ? Math.round((kernel.received / kernel.total) * 100) : 0
    return (
      <Screen>
        <CloudDownloadIcon className="size-8 text-info-ink" />
        <h2 className="mt-3 text-reading font-semibold text-foreground">{_t("screen.preparingPrefix")} {node.name}  {_t("screen.preparingSuffix")}</h2>
        <p className="mt-1 text-label text-muted-foreground">
          {_t("screen.downloading")} {kernel.product} {kernel.version}{_t("screen.sourcePrefix")}{kernel.source}）
        </p>
        <div className="mt-4 h-1.5 w-full overflow-hidden rounded-full bg-muted">
          <div className="h-full rounded-full bg-info transition-[width] duration-250 ease-smooth-out" style={{ width: `${percent}%` }} />
        </div>
        <div className="mt-1.5 flex w-full justify-between text-label text-muted-foreground tabular-nums">
          <span>
            {percent}% · {Math.round(kernel.received / MB)} / {Math.round(kernel.total / MB)} MB
          </span>
          <span>{kernel.bytesPerSecond ? `${(kernel.bytesPerSecond / MB).toFixed(1)} MB/s` : ""}</span>
        </div>
        <Button size="sm" variant="ghost" className="mt-3" onClick={onCancel}>
          {_t("action.cancel")}</Button>
      </Screen>
    )
  }
  if (kernel.state === "starting" || kernel.state === "unknown") {
    const label = `${_t("screen.preparingPrefix")} ${node.name} ${_t("screen.startingSuffix")}${kernel.state === "starting" ? ` ${kernel.product}` : _t("title")}…`
    return (
      <div className="flex min-h-0 flex-1 flex-col bg-background">
        <PanelLoadingState label={label} delayMs={0} className="flex-1" />
      </div>
    )
  }
  if (kernel.state === "missing-libs") {
    return (
      <Screen>
        <TriangleAlertIcon className="size-7 text-warning-ink" />
        <h2 className="mt-3 text-reading font-semibold text-foreground">{node.name}  {_t("screen.missingLibs")}</h2>
        <p className="mt-1 font-mono text-label text-muted-foreground">{kernel.libraries.join("  ")}</p>
        <div className="mt-3 w-full text-left">
          <CopyText text={kernel.command} what={_t("screen.installCmd")} />
        </div>
        <Button size="sm" className="mt-3" onClick={onRetry}>
          <RotateCwIcon />
          {_t("screen.installedRetry")}</Button>
      </Screen>
    )
  }
  if (kernel.state === "offline") {
    return (
      <Screen>
        <UnplugIcon className="size-7 text-muted-foreground" />
        <h2 className="mt-3 text-reading font-semibold text-foreground">{node.name}  {_t("screen.offline")}</h2>
        <p className="mt-1 text-label text-muted-foreground">{_t("screen.offlineHint")}</p>
        <Button size="sm" variant="outline" className="mt-3" onClick={onUseLocal}>
          <MonitorIcon />
          {_t("screen.openLocally")}</Button>
      </Screen>
    )
  }
  if (kernel.state === "failed") {
    return (
      <Screen>
        <TriangleAlertIcon className="size-7 text-destructive" />
        <h2 className="mt-3 text-reading font-semibold text-foreground">{node.name}  {_t("screen.notReadySuffix")}</h2>
        <p className="mt-1 text-label text-muted-foreground">{kernel.message}</p>
        <Button size="sm" className="mt-3" onClick={onRetry}>
          <RotateCwIcon />
          {_t("action.retry")}</Button>
      </Screen>
    )
  }
  return null
}

export function CrashScreen({ browser, nodeName, onReload }: { browser: boolean; nodeName: string; onReload: () => void }) {
  const _t = useT(NS)
  return (
    <Screen>
      <ZapOffIcon className="size-7 text-muted-foreground" />
      <h2 className="mt-3 text-reading font-semibold text-foreground">{browser ? _t("screen.browserExited", { node: nodeName }) : _t("screen.crashed")}</h2>
      <p className="mt-1 text-label text-muted-foreground">
        {browser ? _t("screen.browserExitedDesc") : _t("screen.rendererExitedDesc")}
      </p>
      <Button size="sm" className="mt-3" onClick={onReload}>
        <RotateCwIcon />
        {browser ? _t("action.reopen") : _t("action.reload")}
      </Button>
    </Screen>
  )
}

/* -------------------------------------------------------------------------- */
/* 新标签页                                                                      */
/* -------------------------------------------------------------------------- */

const selectNodes = (service: BrowserSessionsService) => service.nodes()

export function NewTabScreen({ page, onOpen }: { page: BrowserPage; onOpen: (url: string) => void }) {
  const _t = useT(NS)
  const service = useBrowserSessions()
  const nodes = useBrowserValue(selectNodes)
  const sites = useBrowserValue(
    React.useCallback(
      (s: BrowserSessionsService) => s.suggestions(page.conversationId, "", page.nodeId),
      [page.conversationId, page.nodeId]
    )
  )
  const tiles = React.useMemo(() => sites.slice(0, 8), [sites])
  const node = nodes.find((item) => item.id === page.nodeId) ?? nodes[0]!
  return (
    <div className="absolute inset-0 z-10 overflow-y-auto bg-background">
      <div className="mx-auto flex max-w-xl flex-col px-6 pt-[12vh] pb-8">
        <div className="flex items-center justify-between">
          <span className="text-label text-muted-foreground">{_t("ntp.frequent")}</span>
          <DropdownMenu>
            <DropdownMenuTrigger asChild>
              <button
                type="button"
                className="vtl-press flex h-7 items-center gap-1.5 rounded-md px-2 text-label text-muted-foreground outline-none hover:bg-muted hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/40 aria-expanded:bg-muted"
              >
                <MonitorIcon className="size-3.5" />{_t("ntp.openOnPrefix")} {node.name}  {_t("ntp.openOnSuffix")}</button>
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end" className={MENU_CONTENT_CLASS}>
              {nodes.map((item) => (
                <Menu.ChoiceItem
                  key={item.id}
                  icon={MonitorIcon}
                  label={item.name}
                  value={item.online ? undefined : _t("screen.offline")}
                  disabled={!item.online}
                  selected={item.id === page.nodeId}
                  closeOnSelect
                  onSelect={() => service.moveToNode(page.id, item.id)}
                />
              ))}
            </DropdownMenuContent>
          </DropdownMenu>
        </div>
        <div className="mt-2 grid grid-cols-4 gap-2">
          {tiles.map((site) => (
            <Hint key={site.url} label={site.url} side="bottom">
              <button
                type="button"
                onClick={() => onOpen(site.url)}
                className="vtl-card-hover flex flex-col items-center gap-2 rounded-lg px-2 pt-3 pb-2 outline-none focus-visible:ring-2 focus-visible:ring-ring/40"
              >
                <span className="grid size-10 place-items-center rounded-full bg-muted">
                  <Favicon src={site.favicon} className="size-5" />
                </span>
                <span className="w-full truncate text-center text-label text-foreground">{site.title}</span>
              </button>
            </Hint>
          ))}
        </div>
        {tiles.length === 0 ? (
          <div className="mt-6 flex flex-col items-center text-body text-muted-foreground">
            <GlobeIcon className="size-6" />
            <span className="mt-2">{_t("ntp.hint")}</span>
          </div>
        ) : null}
      </div>
    </div>
  )
}
