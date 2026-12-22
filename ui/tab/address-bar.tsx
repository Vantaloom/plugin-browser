import * as React from "react"
import {
  AppWindowIcon,
  BotIcon,
  ClockIcon,
  GlobeIcon,
  InfoIcon,
  KeyRoundIcon,
  LockIcon,
  MonitorIcon,
  SearchIcon,
  TriangleAlertIcon,
  UserRoundIcon,
} from "lucide-react"

import { Popover, PopoverAnchor, PopoverContent, PopoverTrigger } from "@vantaloom/ui/components/popover"
import { cn } from "@vantaloom/ui/lib/utils"
import { Hint } from "@vantaloom/plugin-sdk/shared/hint"
import { useT, useTranslateLabel } from "@vantaloom/plugin-sdk/shared/i18n"

import {
  type BrowserNode,
  type BrowserPage,
  type BrowserSessionsService,
  type BrowserSuggestion,
  siteOf,
  useBrowserSessions,
  useBrowserValue,
  useSearchEngine,
  useShareFor,
} from "../sessions/api"

import { MESSAGES, NS } from "./i18n"
import { Favicon, looksLikeUrl, toNavigableUrl } from "./parts"

const NO_SUGGESTIONS: readonly BrowserSuggestion[] = []

const SECURITY = {
  secure: { Icon: LockIcon, label: MESSAGES.zh["security.secure"], detail: MESSAGES.zh["security.secureDesc"], className: "" },
  insecure: { Icon: TriangleAlertIcon, label: MESSAGES.zh["security.insecure"], detail: MESSAGES.zh["security.insecureDesc"], className: "text-destructive" },
  local: { Icon: InfoIcon, label: MESSAGES.zh["security.local"], detail: MESSAGES.zh["security.localDesc"], className: "" },
  internal: { Icon: InfoIcon, label: MESSAGES.zh["security.internal"], detail: MESSAGES.zh["security.internalDesc"], className: "" },
} as const

/** 显示用：百分号编码还原成字（中文搜索词不显示成 %E9…）。 */
function decodeForDisplay(text: string): string {
  try {
    return decodeURIComponent(text.replace(/\+/g, "%20"))
  } catch {
    return text
  }
}

/** 没在编辑时的网址：主机正文色、其余灰一档。 */
function FormattedUrl({ url }: { url: string }) {
  try {
    const parsed = new URL(url)
    if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return <span className="text-foreground">{url}</span>
    const rest = decodeForDisplay(`${parsed.pathname === "/" ? "" : parsed.pathname}${parsed.search}${parsed.hash}`)
    return (
      <>
        <span className="text-foreground">{parsed.host}</span>
        <span className="text-muted-foreground">{rest}</span>
      </>
    )
  } catch {
    return <span className="text-foreground">{url}</span>
  }
}

type Candidate = { kind: "go"; url: string; text: string } | BrowserSuggestion

export function AddressBar({
  page,
  node,
  inputRef,
  onNavigate,
  onOpenInNewTab,
  onSwitchTo,
}: {
  page: BrowserPage
  node: BrowserNode | undefined
  inputRef: React.RefObject<HTMLInputElement | null>
  onNavigate: (url: string) => void
  onOpenInNewTab: (url: string) => void
  onSwitchTo: (pageId: string) => void
}) {
  const _t = useT(NS)
  const tl = useTranslateLabel()
  const service = useBrowserSessions()
  const engine = useSearchEngine(page.nodeId)
  const share = useShareFor(page)
  const site = page.url ? siteOf(page.url) : ""
  const [editing, setEditing] = React.useState(false)
  const [draft, setDraft] = React.useState("")
  const [highlight, setHighlight] = React.useState(0)
  const [typed, setTyped] = React.useState(false)
  const query = draft
  const suggestions = useBrowserValue(
    React.useCallback(
      (s: BrowserSessionsService) => (editing && typed ? s.suggestions(page.conversationId, query, page.nodeId) : NO_SUGGESTIONS),
      [editing, typed, page.conversationId, page.nodeId, query]
    )
  )
  const candidates: Candidate[] = React.useMemo(() => {
    const list: Candidate[] = []
    if (editing && typed && draft.trim()) list.push({ kind: "go", url: toNavigableUrl(draft, engine), text: draft.trim() })
    for (const item of suggestions) {
      if (!list.some((existing) => existing.url === item.url)) list.push(item)
    }
    return list
  }, [draft, editing, engine, suggestions, typed])

  const begin = () => {
    setEditing(true)
    setTyped(false)
    setDraft(page.url)
    setHighlight(0)
    window.setTimeout(() => inputRef.current?.select(), 0)
  }
  const end = () => {
    setEditing(false)
    setTyped(false)
  }
  const commit = (candidate: Candidate | undefined, newTab: boolean) => {
    const target = candidate ?? (draft.trim() ? ({ kind: "go", url: toNavigableUrl(draft, engine), text: draft } as Candidate) : undefined)
    end()
    inputRef.current?.blur()
    if (!target) return
    if (target.kind === "open-page" && target.pageId && !newTab) onSwitchTo(target.pageId)
    else if (newTab) onOpenInNewTab(target.url)
    else onNavigate(target.url)
  }

  // 网页自己换了网址（新标签页上点了网站、网页里跳转）而人没在打字：退出编辑，显示新网址。
  const lastUrlRef = React.useRef(page.url)
  React.useEffect(() => {
    if (lastUrlRef.current === page.url) return
    lastUrlRef.current = page.url
    if (!typed) {
      setEditing(false)
      if (page.url) inputRef.current?.blur()
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps -- 只看网址变化
  }, [page.url])

  const security = SECURITY[page.url ? page.security : "internal"]
  const open = editing && typed && candidates.length > 0

  return (
    <Popover open={open}>
      <PopoverAnchor asChild>
        <div
          className={cn(
            "flex h-7 min-w-0 flex-1 items-center gap-1 rounded-md pr-1 pl-1 transition-colors duration-150",
            editing ? "bg-background ring-1 ring-ring/60" : "bg-muted/70 hover:bg-muted"
          )}
        >
          {page.url ? (
            <Popover>
              <Hint label={tl(security.label)} side="bottom">
                <PopoverTrigger asChild>
                  <button
                    type="button"
                    aria-label={_t("info.siteInfo", { label: tl(security.label) })}
                    className={cn(
                      "vtl-press grid size-5 shrink-0 place-items-center rounded-sm text-muted-foreground outline-none hover:bg-background/80 hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/40 [&_svg]:size-3.5",
                      security.className
                    )}
                  >
                    <security.Icon />
                  </button>
                </PopoverTrigger>
              </Hint>
              <PopoverContent align="start" sideOffset={8} className="w-72 p-3">
                <div className={cn("flex items-center gap-1.5 text-body font-medium text-foreground", security.className)}>
                  <security.Icon className="size-4" />
                  {tl(security.label)}
                </div>
                <p className="mt-1 text-label text-muted-foreground">{tl(security.detail)}</p>
                {node && !node.local ? (
                  <p className="mt-2 flex items-center gap-1.5 text-label text-muted-foreground">
                    <MonitorIcon className="size-3.5" />
                    {_t("info.runningOnPrefix")} {node.name} {_t("info.runningOnSuffix")}
                  </p>
                ) : null}
                <div className="mt-3 border-t border-border pt-2">
                  <div className="flex h-7 items-center gap-1.5 text-label text-muted-foreground">
                    {page.profile === "personal" ? <UserRoundIcon className="size-3.5" /> : <BotIcon className="size-3.5" />}
                    <span>{_t("info.profile")}</span>
                    <span className="ml-auto text-foreground">
                      {page.profile === "personal" ? _t("info.profileYours") : _t("info.profileAgent")}
                    </span>
                  </div>
                  {page.profile === "isolated" && site ? (
                    share ? (
                      <div className="flex h-7 items-center gap-1.5 text-label text-muted-foreground">
                        <KeyRoundIcon className="size-3.5 text-vivid-violet" />
                        <span className="min-w-0 truncate">
                          {_t("info.usingLoginPrefix")} {site} {_t("authShare.suffix")}
                        </span>
                        <button
                          type="button"
                          onClick={() => service.revokeShare(share.id, page.nodeId)}
                          className="vtl-press ml-auto shrink-0 rounded-md px-1.5 py-0.5 text-foreground outline-none hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring/40"
                        >
                          {_t("action.unshare")}
                        </button>
                      </div>
                    ) : (
                      <Hint label={_t("info.shareToAgent")} side="bottom">
                        <button
                          type="button"
                          onClick={() => service.share(page.conversationId, site, page.nodeId)}
                          className="vtl-press -mx-1.5 flex h-7 w-[calc(100%+0.75rem)] items-center gap-1.5 rounded-md px-1.5 text-label text-foreground outline-none hover:bg-muted focus-visible:ring-2 focus-visible:ring-ring/40"
                        >
                          <KeyRoundIcon className="size-3.5 text-muted-foreground" />
                          <span className="min-w-0 truncate">
                            {_t("info.shareLoginPrefix")} {site} {_t("info.shareLoginSuffix")}
                          </span>
                        </button>
                      </Hint>
                    )
                  ) : null}
                </div>
              </PopoverContent>
            </Popover>
          ) : (
            <SearchIcon className="mx-0.5 size-3.5 shrink-0 text-muted-foreground" />
          )}
          <div className="relative min-w-0 flex-1">
            <input
              ref={inputRef}
              value={editing ? draft : page.url}
              onChange={(event) => {
                setDraft(event.target.value)
                setTyped(true)
                setHighlight(0)
              }}
              onFocus={() => {
                if (!editing) begin()
              }}
              onBlur={end}
              onKeyDown={(event) => {
                if (event.key === "ArrowDown") {
                  event.preventDefault()
                  setHighlight((index) => Math.min(candidates.length - 1, index + 1))
                } else if (event.key === "ArrowUp") {
                  event.preventDefault()
                  setHighlight((index) => Math.max(0, index - 1))
                } else if (event.key === "Enter") {
                  event.preventDefault()
                  commit(open ? candidates[highlight] : undefined, event.altKey)
                } else if (event.key === "Escape") {
                  event.preventDefault()
                  end()
                  inputRef.current?.blur()
                }
              }}
              placeholder={_t("toolbar.searchPlaceholder", { engine: engine.name })}
              aria-label={_t("toolbar.addressBar")}
              spellCheck={false}
              className={cn(
                "h-7 w-full min-w-0 bg-transparent text-body outline-none select-text placeholder:text-muted-foreground",
                editing ? "text-foreground" : "text-transparent"
              )}
            />
            {editing || !page.url ? null : (
              <span className="pointer-events-none absolute inset-0 flex items-center truncate text-body whitespace-nowrap">
                <FormattedUrl url={page.url} />
              </span>
            )}
          </div>
          {!editing && Math.abs(page.zoom - 1) > 0.001 ? (
            <Hint label={_t("toolbar.zoom")} side="bottom">
              <span className="shrink-0 rounded-sm bg-background/80 px-1 text-caption text-muted-foreground tabular-nums">
                {Math.round(page.zoom * 100)}%
              </span>
            </Hint>
          ) : null}
          {!editing && page.url && page.profile === "isolated" ? (
            share ? (
              <Hint label={_t("toolbar.shareLoginHint", { site: share.site })} side="bottom">
                <span className="flex shrink-0 items-center gap-1 rounded-sm bg-vivid-violet/10 px-1 text-caption text-vivid-violet">
                  <KeyRoundIcon className="size-3 shrink-0" />
                  {_t("toolbar.shareLogin")}
                </span>
              </Hint>
            ) : (
              <Hint label={_t("toolbar.isolatedHint")} side="bottom">
                <span className="flex shrink-0 items-center gap-1 rounded-sm bg-background/80 px-1 text-caption text-muted-foreground">
                  <BotIcon className="size-3 shrink-0" />
                  {_t("toolbar.isolated")}
                </span>
              </Hint>
            )
          ) : null}
          {!editing && node && !node.local ? (
            <Hint label={node.name} side="bottom">
              <span className="flex max-w-32 shrink-0 items-center gap-1 rounded-sm bg-background/80 px-1 text-caption text-muted-foreground">
                <MonitorIcon className="size-3 shrink-0" />
                <span className="truncate">{node.name}</span>
              </span>
            </Hint>
          ) : null}
        </div>
      </PopoverAnchor>
      <PopoverContent
        align="start"
        sideOffset={4}
        onOpenAutoFocus={(event) => event.preventDefault()}
        onCloseAutoFocus={(event) => event.preventDefault()}
        className="p-1"
        style={{ width: "var(--radix-popper-anchor-width)" }}
      >
        {candidates.map((candidate, index) => {
          const Icon =
            candidate.kind === "go"
              ? looksLikeUrl(candidate.text)
                ? GlobeIcon
                : SearchIcon
              : candidate.kind === "open-page"
                ? AppWindowIcon
                : ClockIcon
          return (
            <button
              key={`${candidate.kind}:${candidate.url}`}
              type="button"
              onMouseDown={(event) => event.preventDefault()}
              onPointerEnter={() => setHighlight(index)}
              onClick={() => commit(candidate, false)}
              className={cn(
                "flex h-8 w-full min-w-0 items-center gap-2 rounded-sm px-2 text-left text-body outline-none",
                index === highlight && "bg-muted"
              )}
            >
              {candidate.kind !== "go" && candidate.favicon ? (
                <Favicon src={candidate.favicon} className="size-4" />
              ) : (
                <Icon className="size-4 shrink-0 text-muted-foreground" />
              )}
              <span className="min-w-0 truncate text-foreground">
                {candidate.kind === "go"
                  ? looksLikeUrl(candidate.text)
                    ? candidate.url.replace(/^https?:\/\//, "")
                    : `${candidate.text}`
                  : candidate.title}
              </span>
              <span className="min-w-0 shrink truncate text-label text-muted-foreground">
                {candidate.kind === "go"
                  ? looksLikeUrl(candidate.text)
                    ? _t("action.open")
                    : _t("toolbar.searchWith", { engine: engine.name })
                  : candidate.kind === "open-page"
                    ? _t("action.switchToTab")
                    : candidate.url.replace(/^https?:\/\//, "")}
              </span>
            </button>
          )
        })}
      </PopoverContent>
    </Popover>
  )
}
