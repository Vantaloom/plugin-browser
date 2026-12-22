// 浏览器标签里几处共用的小件：网站图标、可复制的一行命令、地址栏里打的字怎么变成网址、标签条上的图标。

import * as React from "react"
import { CheckIcon, CopyIcon, GlobeIcon, LoaderCircleIcon } from "lucide-react"

import { toast } from "@vantaloom/ui/components/sonner"
import { copyTextToClipboard } from "@vantaloom/ui/lib/clipboard"
import { cn } from "@vantaloom/ui/lib/utils"
import { Hint } from "@vantaloom/plugin-sdk/shared/hint"

import { type BrowserPage, type SearchEngine, searchUrl } from "../sessions/api"
import { useT } from "@vantaloom/plugin-sdk/shared/i18n"
import { NS } from "./i18n"

/** 打的字像网址就给网址（localhost / IP 补 http，域名补 https），不像给 null。 */
function asUrl(text: string): string | null {
  const value = text.trim()
  if (/^(https?|about|chrome|view-source|file):/i.test(value)) return value
  if (/^localhost(:\d+)?(\/|$)/i.test(value) || /^\d{1,3}(\.\d{1,3}){3}(:\d+)?(\/|$)/.test(value)) return `http://${value}`
  if (/^[^\s/]+\.[a-z]{2,}(:\d+)?(\/\S*)?$/i.test(value)) return `https://${value}`
  return null
}

/** 地址栏里打的字：像网址的当网址，否则用默认搜索引擎（设置 → 浏览器）搜。 */
export function toNavigableUrl(text: string, engine: SearchEngine): string {
  const value = text.trim()
  if (!value) return ""
  return asUrl(value) ?? searchUrl(engine, value)
}

/** 打的字是不是网址（地址栏候选的第一行写「打开」还是「搜索」）。 */
export function looksLikeUrl(text: string): boolean {
  return asUrl(text) !== null
}

export function Favicon({ src, className }: { src?: string; className?: string }) {
  const [broken, setBroken] = React.useState(false)
  if (!src || broken) return <GlobeIcon className={cn("shrink-0 text-muted-foreground", className)} />
  // eslint-disable-next-line @next/next/no-img-element -- 网站图标（data / 远程地址）
  return <img src={src} alt="" className={cn("shrink-0 rounded-xs", className)} onError={() => setBroken(true)} />
}

/** 标签条上的图标：载入中转圈，否则网站图标。 */
export function PageTabIcon({ page }: { page: BrowserPage | undefined }) {
  if (page?.loading) return <LoaderCircleIcon className="size-4 animate-spin text-muted-foreground" />
  return <Favicon src={page?.favicon} className="size-4" />
}

/** 一行要复制的命令（等宽，右边复制按钮）。 */
export function CopyText({ text, what }: { text: string; what: string }) {
  const _t = useT(NS)
  const [copied, setCopied] = React.useState(false)
  return (
    <div className="flex items-center gap-2 rounded-lg border border-border bg-muted/50 py-1.5 pr-1 pl-3">
      <Hint label={text} side="top">
        <code className="min-w-0 flex-1 truncate font-mono text-label text-foreground select-text">
          {text}
        </code>
      </Hint>
      <Hint label={copied ? _t("copy.copied") : _t("copy.actionWhat", { what })} side="top">
        <button
          type="button"
          aria-label={_t("copy.actionWhat", { what })}
          onClick={() =>
            void copyTextToClipboard(text).then((ok) => {
              if (!ok) return toast.error(_t("copy.failed"))
              setCopied(true)
              window.setTimeout(() => setCopied(false), 1200)
            })
          }
          className="vtl-press grid size-6 shrink-0 place-items-center rounded-md text-muted-foreground outline-none hover:bg-muted hover:text-foreground focus-visible:ring-2 focus-visible:ring-ring/40 [&_svg]:size-3.5"
        >
          {copied ? <CheckIcon className="text-success-ink" /> : <CopyIcon />}
        </button>
      </Hint>
    </div>
  )
}
