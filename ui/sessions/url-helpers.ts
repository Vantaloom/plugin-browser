import { t } from "@vantaloom/plugin-sdk/shared/i18n"

import type { BrowserPage, BrowserSettings, SearchEngine } from "./api"
import { NS } from "./i18n"

export const BUILTIN_SEARCH_ENGINES: readonly SearchEngine[] = [
  {
    id: "bing",
    get name() {
      return t(NS, "engine.bing")
    },
    url: "https://cn.bing.com/search?q=%s",
  },
  {
    id: "baidu",
    get name() {
      return t(NS, "engine.baidu")
    },
    url: "https://www.baidu.com/s?wd=%s",
  },
  { id: "google", name: "Google", url: "https://www.google.com/search?q=%s" },
  { id: "duckduckgo", name: "DuckDuckGo", url: "https://duckduckgo.com/?q=%s" },
]

/** 修饰键位（同 CDP：Alt 1 · Ctrl 2 · Meta 4 · Shift 8）。 */
export const MODIFIER = { alt: 1, ctrl: 2, meta: 4, shift: 8 } as const

/** 地址栏里那一串：http(s) 去掉协议，其余原样。 */
export function displayUrl(url: string): string {
  return url.replace(/^https?:\/\//, "").replace(/\/$/, "")
}

export function hostOf(url: string): string {
  try {
    return new URL(url).host
  } catch {
    return url
  }
}

/** 网站（可注册域名）：去掉端口与 www.，两级的国家后缀（com.cn）多留一段。真后端按公共后缀表算。 */
export function siteOf(url: string): string {
  let host: string
  try {
    host = new URL(url).hostname
  } catch {
    return ""
  }
  if (!host || /^\d{1,3}(\.\d{1,3}){3}$/.test(host) || !host.includes(".")) return host
  const labels = host.replace(/^www\./, "").split(".")
  const twoLevel = /^(com|net|org|gov|edu|co|ac)\.[a-z]{2}$/.test(labels.slice(-2).join("."))
  return labels.slice(twoLevel ? -3 : -2).join(".")
}

/** 所有搜索引擎（内置的在前）与默认的那个（找不到回落到第一个）。 */
export function searchEnginesOf(settings: BrowserSettings): readonly SearchEngine[] {
  return [...BUILTIN_SEARCH_ENGINES, ...settings.customEngines]
}

export function currentSearchEngine(settings: BrowserSettings): SearchEngine {
  return (
    BUILTIN_SEARCH_ENGINES.find((engine) => engine.id === settings.searchEngine) ??
    settings.customEngines.find((engine) => engine.id === settings.searchEngine) ??
    BUILTIN_SEARCH_ENGINES[0]!
  )
}

/** 拿搜索词换出网址（%s 换成编码过的词；模板里没有 %s 就接在后面）。 */
export function searchUrl(engine: SearchEngine, query: string): string {
  const term = encodeURIComponent(query)
  return engine.url.includes("%s") ? engine.url.replaceAll("%s", term) : `${engine.url}${term}`
}

/** 标签上显示的名字。 */
export function pageTitle(page: Pick<BrowserPage, "url" | "title">): string {
  if (!page.url) return t(NS, "tab.newTab")
  return page.title.trim() || displayUrl(page.url)
}
