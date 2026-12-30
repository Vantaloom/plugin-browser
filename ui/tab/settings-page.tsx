// 定制与扩展 → 扩展 → 浏览器（浏览器插件自己贡献的一页）：
//   · 搜索引擎：内置几个 + 自定义（名字 + 带 %s 的网址），点一行设为默认；地址栏里打的字不像网址时用它搜，
//     agent 的浏览器工具拿搜索词开网页时也用它；
//   · 共享给 agent 的登录状态：agent 开的网页用它自己的浏览数据（每个会话各自隔离），你共享给它的网站列在这，随时取消；
//   · 浏览器内核：每台机器用的是哪个 Chromium（系统里装的 / 下载的 / 指定的），没准备过的第一次开网页时才准备。

import * as React from "react"
import { CheckIcon, CopyIcon, KeyRoundIcon, MonitorIcon, PlusIcon, SearchIcon, Trash2Icon, XIcon } from "lucide-react"

import { Button } from "@vantaloom/ui/components/button"
import {
  ContextMenu,
  ContextMenuContent,
  type ContextMenuTarget,
  ContextMenuItem,
  ContextMenuSeparator,
  ContextMenuTrigger,
} from "@vantaloom/ui/components/context-menu"
import { Input } from "@vantaloom/ui/components/input"
import { toast } from "@vantaloom/ui/components/sonner"
import { copyTextToClipboard } from "@vantaloom/ui/lib/clipboard"
import { cn } from "@vantaloom/ui/lib/utils"
import { useWorkbench } from "@vantaloom/workbench-kernel"
import { Hint } from "@vantaloom/plugin-sdk/shared/hint"

import {
  BUILTIN_SEARCH_ENGINES,
  type BrowserKernel,
  type BrowserSessionsService,
  type BrowserShare,
  type SearchEngine,
  searchEnginesOf,
  useBrowserSessions,
  useBrowserSettings,
  useBrowserValue,
} from "../sessions/api"
import { useConversations } from "@vantaloom/plugin-sdk/plugins/conversation-data/api"
import { t, useT } from "@vantaloom/plugin-sdk/shared/i18n"
import { NS } from "./i18n"

const selectNodes = (service: BrowserSessionsService) => service.nodes()
const selectShares = (service: BrowserSessionsService) => service.shares()

/** 「定制与扩展」弹窗里的「浏览器」页（页标题与滚动列由弹窗给）。 */
export function BrowserSettingsPage() {
  return (
    <div className="flex flex-col gap-6">
      <SearchEngineSection />
      <SharesSection />
      <KernelSection />
    </div>
  )
}

function Section({ title, children }: { title: string; children: React.ReactNode }) {
  return (
    <section className="flex flex-col gap-2">
      <h2 className="px-1 text-caption font-medium text-muted-foreground">{title}</h2>
      <div className="divide-y divide-border overflow-hidden rounded-lg border border-border bg-background">{children}</div>
    </section>
  )
}

/** 一行：左边图标 + 名字，右边值或按钮（不放副标题）。 */
function Row({
  icon,
  label,
  value,
  children,
  onClick,
  selected,
  title,
  contextMenu,
  menuTarget,
}: {
  icon: React.ReactNode
  label: React.ReactNode
  value?: React.ReactNode
  children?: React.ReactNode
  onClick?: () => void
  selected?: boolean
  title?: string
  contextMenu?: React.ReactNode
  menuTarget?: ContextMenuTarget
}) {
  const body = (
    <>
      <span className="flex size-4 shrink-0 items-center justify-center text-muted-foreground [&_svg]:size-4">{icon}</span>
      <span className="min-w-0 shrink-0 truncate text-body text-foreground">{label}</span>
      <span className="min-w-0 flex-1 truncate text-right text-label text-muted-foreground">{value}</span>
      {children}
      {selected !== undefined ? (
        <CheckIcon className={cn("size-4 shrink-0 text-foreground", !selected && "invisible")} />
      ) : null}
    </>
  )
  const className = "group/row flex h-10 w-full items-center gap-2.5 px-3"
  const element = onClick ? (
    <div
      role="button"
      tabIndex={0}
      onClick={onClick}
      onKeyDown={(event) => {
        if (event.key === "Enter" || event.key === " ") {
          event.preventDefault()
          onClick()
        }
      }}
      className={cn(className, "cursor-pointer text-left outline-none hover:bg-muted/50 focus-visible:bg-muted/60")}
    >
      {body}
    </div>
  ) : (
    <div className={className}>{body}</div>
  )
  if (!contextMenu) {
    return (
      <Hint label={title} side="top">
        {element}
      </Hint>
    )
  }
  return (
    <ContextMenu>
      <Hint label={title} side="top">
        <ContextMenuTrigger asChild>{element}</ContextMenuTrigger>
      </Hint>
      <ContextMenuContent menuTarget={menuTarget} className="min-w-44">{contextMenu}</ContextMenuContent>
    </ContextMenu>
  )
}

/* -------------------------------------------------------------------------- */
/* 搜索引擎                                                                      */
/* -------------------------------------------------------------------------- */

function templateLabel(url: string): string {
  return url.replace(/^https?:\/\//, "")
}

function SearchEngineSection() {
  const _t = useT(NS)
  const ctx = useWorkbench()
  const targetNodeId = ctx.backend?.nodeId || "local"
  const service = useBrowserSessions()
  const scoped = React.useMemo(
    () => (service.forNode ? service.forNode(targetNodeId) : service),
    [service, targetNodeId]
  )
  const settings = useBrowserSettings(targetNodeId)
  const engines = searchEnginesOf(settings)
  const [adding, setAdding] = React.useState(false)
  React.useEffect(() => {
    setAdding(false)
  }, [targetNodeId])
  const choose = (engine: SearchEngine) => scoped.updateSettings({ searchEngine: engine.id })
  const remove = (engine: SearchEngine) =>
    scoped.updateSettings({ customEngines: settings.customEngines.filter((item) => item.id !== engine.id) })
  return (
    <Section title={_t("settings.searchEngines")}>
      {engines.map((engine) => {
        const custom = !BUILTIN_SEARCH_ENGINES.includes(engine)
        return (
          <Row
            key={engine.id}
            icon={<SearchIcon />}
            label={engine.name}
            menuTarget={{ kind: "browser.search-engine", id: engine.id }}
            value={templateLabel(engine.url)}
            selected={engine.id === settings.searchEngine}
            onClick={() => choose(engine)}
            title={engine.url}
            contextMenu={
              <>
                <ContextMenuItem disabled={engine.id === settings.searchEngine} onSelect={() => choose(engine)}>
                  <CheckIcon />
                  {_t("settings.setDefault")}</ContextMenuItem>
                <ContextMenuItem
                  onSelect={() => {
                    void copyTextToClipboard(engine.url).then((ok) => {
                      if (ok) toast.success(_t("copy.copiedUrl"))
                      else toast.error(_t("copy.failed"))
                    })
                  }}
                >
                  <CopyIcon />
                  {_t("copy.url")}</ContextMenuItem>
                {custom ? (
                  <>
                    <ContextMenuSeparator />
                    <ContextMenuItem variant="destructive" onSelect={() => remove(engine)}>
                      <Trash2Icon />
                      {_t("action.delete")}</ContextMenuItem>
                  </>
                ) : null}
              </>
            }
          >
            {custom ? (
              <Hint label={_t("action.remove")} side="top">
                <button
                  type="button"
                  aria-label={_t("action.removeNamed", { name: engine.name })}
                  onClick={(event) => {
                    event.stopPropagation()
                    remove(engine)
                  }}
                  className="vtl-press grid size-6 shrink-0 place-items-center rounded-md text-muted-foreground opacity-0 outline-none group-hover/row:opacity-100 hover:bg-muted hover:text-foreground focus-visible:opacity-100 focus-visible:ring-2 focus-visible:ring-ring/40 [&_svg]:size-3.5"
                >
                  <Trash2Icon />
                </button>
              </Hint>
            ) : null}
          </Row>
        )
      })}
      {adding ? (
        <AddEngineForm
          key={targetNodeId}
          onCancel={() => setAdding(false)}
          onAdd={(name, url) => {
            const engine: SearchEngine = { id: `custom-${Date.now().toString(36)}`, name, url }
            scoped.updateSettings({ customEngines: [...settings.customEngines, engine], searchEngine: engine.id })
            setAdding(false)
          }}
        />
      ) : (
        <Row icon={<PlusIcon />} label={_t("settings.addSearchEngine")} onClick={() => setAdding(true)} />
      )}
    </Section>
  )
}

function AddEngineForm({ onAdd, onCancel }: { onAdd: (name: string, url: string) => void; onCancel: () => void }) {
  const _t = useT(NS)
  const [name, setName] = React.useState("")
  const [url, setUrl] = React.useState("")
  const nameRef = React.useRef<HTMLInputElement>(null)
  React.useEffect(() => nameRef.current?.focus(), [])
  const trimmedUrl = url.trim()
  const problem = !name.trim()
    ? _t("settings.nameRequired")
    : !/^https?:\/\/\S+$/i.test(trimmedUrl)
      ? _t("settings.urlScheme")
      : !trimmedUrl.includes("%s")
        ? _t("settings.urlQueryHint")
        : ""
  const submit = () => {
    if (!problem) onAdd(name.trim(), trimmedUrl)
  }
  return (
    <form
      className="flex items-center gap-2 px-3 py-2"
      onSubmit={(event) => {
        event.preventDefault()
        submit()
      }}
      onKeyDown={(event) => {
        if (event.key === "Escape") onCancel()
      }}
    >
      <Input ref={nameRef} value={name} onChange={(event) => setName(event.target.value)} placeholder={_t("field.name")} aria-label={_t("field.name")} className="h-8 w-28 shrink-0" />
      <Input
        value={url}
        onChange={(event) => setUrl(event.target.value)}
        placeholder="https://example.com/search?q=%s"
        aria-label={_t("field.url")}
        spellCheck={false}
        className="h-8 min-w-0 flex-1 font-mono"
      />
      <Button type="button" variant="ghost" size="sm" onClick={onCancel}>
        {_t("action.cancel")}</Button>
      <Hint label={problem || undefined} side="top">
        <span className="inline-flex">
          <Button type="submit" size="sm" disabled={Boolean(problem)}>
            {_t("action.add")}</Button>
        </span>
      </Hint>
    </form>
  )
}

/* -------------------------------------------------------------------------- */
/* 共享给 agent 的登录状态                                                          */
/* -------------------------------------------------------------------------- */

function SharesSection() {
  const _t = useT(NS)
  const service = useBrowserSessions()
  const shares = useBrowserValue(selectShares)
  return (
    <Section title={_t("settings.sharedLogins")}>
      {shares.length ? (
        shares.map((share) => <ShareRow key={share.id} share={share} onRevoke={() => service.revokeShare(share.id)} />)
      ) : (
        <Row
          icon={<KeyRoundIcon />}
          label={_t("empty.none")}
          title={_t("settings.sharedLoginsDesc")}
        />
      )}
    </Section>
  )
}

function ShareRow({ share, onRevoke }: { share: BrowserShare; onRevoke: () => void }) {
  const _t = useT(NS)
  const conversations = useConversations()
  const title = conversations.get(share.conversationId)?.record.title ?? share.conversationId
  return (
    <Row
      icon={<KeyRoundIcon />}
      label={share.site}
      menuTarget={{ kind: "browser.share", id: share.id }}
      value={title}
      title={_t("settings.sharedToSession", { title })}
      contextMenu={
        <>
          <ContextMenuItem
            onSelect={() => {
              void copyTextToClipboard(share.site).then((ok) => {
                if (ok) toast.success(_t("copy.copiedSite"))
                else toast.error(_t("copy.failed"))
              })
            }}
          >
            <CopyIcon />
            {_t("copy.site")}</ContextMenuItem>
          <ContextMenuSeparator />
          <ContextMenuItem variant="destructive" onSelect={onRevoke}>
            <XIcon />
            {_t("action.unshare")}</ContextMenuItem>
        </>
      }
    >
      <Button type="button" variant="ghost" size="sm" onClick={onRevoke}>
        {_t("action.unshare")}</Button>
    </Row>
  )
}

/* -------------------------------------------------------------------------- */
/* 浏览器内核                                                                     */
/* -------------------------------------------------------------------------- */

function kernelLabel(kernel: BrowserKernel): string {
  switch (kernel.state) {
    case "ready":
      return `${kernel.product} ${kernel.version.split(".")[0]} · ${
        kernel.source === "system" ? t(NS, "kernel.sourceSystem") : kernel.source === "downloaded" ? t(NS, "kernel.sourceDownloaded") : t(NS, "kernel.sourceCustom")
      }`
    case "starting":
      return t(NS, "kernel.starting", { product: kernel.product })
    case "downloading":
      return t(NS, "kernel.downloading", { product: kernel.product, percent: kernel.total ? Math.round((kernel.received / kernel.total) * 100) : 0 })
    case "missing-libs":
      return t(NS, "kernel.missingLibs")
    case "failed":
      return t(NS, "kernel.notReady")
    case "offline":
      return t(NS, "screen.offline")
    default:
      return t(NS, "kernel.lazyInit")
  }
}

function KernelSection() {
  const _t = useT(NS)
  const nodes = useBrowserValue(selectNodes)
  return (
    <Section title={_t("kernel.title")}>
      {nodes.map((node) => (
        <KernelRow key={node.id} nodeId={node.id} name={node.name} />
      ))}
    </Section>
  )
}

function KernelRow({ nodeId, name }: { nodeId: string; name: string }) {
  const kernel = useBrowserValue(React.useCallback((service: BrowserSessionsService) => service.kernel(nodeId), [nodeId]))
  return <Row icon={<MonitorIcon />} label={name} value={kernelLabel(kernel)} />
}
