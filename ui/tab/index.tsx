// 右侧标签页里的「浏览器」标签——一个标签一个网页，除了网页画面，标签、地址栏、
// 前进后退、对话框、权限、下拉框、查找、右键菜单、下载、内核准备、agent 光标与接管全是我们画的。
// 网页里 target=_blank / window.open、agent 开的网页（服务的 browser/page-opened 事件）各开一个标签；关掉标签网页就关掉。
// agent 接管着的网页：标签上一圈紫色描边、关闭钮换成在呼吸的点，关不掉——先「取消 agent 接管」（标签右键菜单、顶栏「…」、
// 视口顶上的胶囊、试图关时的提示里都有）。「定制与扩展」里的「浏览器」一页（默认搜索引擎、共享出去的登录状态、各台机器的内核）也在这里。
// 数据只经服务 browserSessions（../sessions）；agent 的浏览器工具也在那个插件里，
// 它们发的 agent 事件就是这里画的光标与气泡。设计：docs/research/v3-browser-2026-12/README.md，规格：docs/research/v3-roadmap-2026-12/L19-agent-browser-should.md。

import "./browser.css"

import { GlobeIcon } from "lucide-react"
import type { Context, TabRenderProps } from "@vantaloom/workbench-kernel"

import { pageTitle } from "../sessions/api"
import { SETTINGS_DIALOG_IDS, settingsPagesList, type SettingsPageEntry } from "@vantaloom/plugin-sdk/plugins/settings/extension-points"
import { TABS_SLOTS, type TabMenuContext } from "@vantaloom/plugin-sdk/plugins/tabs/extension-points"
import { registerMessages, t } from "@vantaloom/plugin-sdk/shared/i18n"

import { BrowserTabView, pageIdOf, releaseTab, resetBrowserTabOwners } from "./browser-tab"
import { PageTabIcon } from "./parts"
import { BrowserSettingsPage } from "./settings-page"
import { closeTabsForClosedPage } from "./tab-page-sync"
import { MESSAGES, NS } from "./i18n"

export const inject = ["ui", "shell", "tabs", "browserSessions", "conversations"]

export function apply(ctx: Context): void {
  ctx.effect(() => registerMessages(NS, MESSAGES))
  ctx.effect(() => () => resetBrowserTabOwners(), "tab-browser.owners")
  const pageOf = (tab: Parameters<typeof pageIdOf>[0]) => {
    const id = pageIdOf(tab)
    return id ? ctx.browserSessions.get(id) : undefined
  }
  const agentHeld = (tab: Parameters<typeof pageIdOf>[0]) => {
    const page = pageOf(tab)
    return page && page.control !== "idle" ? page : undefined
  }
  ctx.tabs.registerKind({
    id: "browser",
    persistParams: ["pageId"],
    resourceIds: tab => pageIdOf(tab) ? [pageIdOf(tab)!] : [],
    title: () => t(NS, "title"),
    icon: <GlobeIcon />,
    order: 50,
    singleton: false,
    // 换版本后由 browser/page-opened（restore）按还开着的网页重新开。
    reopensItself: true,
    keywords: t(NS, "keywords"),
    titleOf: (tab) => {
      const page = pageOf(tab)
      return page ? pageTitle(page) : t(NS, "tab.newTab")
    },
    iconOf: (tab) => <PageTabIcon page={pageOf(tab)} />,
    render: (props: TabRenderProps) => <BrowserTabView {...props} />,
    accentOf: (tab) => (agentHeld(tab) ? "agent" : null),
    closeBlocked: (tab) => {
      const page = agentHeld(tab)
      if (!page) return null
      return {
        reason: t(NS, "agent.closeBlocked", { agent: page.agentName ?? "Agent" }),
        release: { label: t(NS, "takeover.cancel"), run: () => ctx.browserSessions.release(page.id) },
      }
    },
    onClose: (tab) => {
      const id = releaseTab(tab)
      if (id) ctx.browserSessions.close(id)
    },
  })
  // 标签右键菜单：agent 接管着的网页多一项「取消 agent 接管」。
  ctx.ui.contributeSlot<TabMenuContext>(TABS_SLOTS.tabMenu, {
    id: "browser.release",
    order: 10,
    render: ({ tab, Item }) => {
      const page = tab.kind === "browser" ? agentHeld(tab) : undefined
      return page ? <Item onSelect={() => ctx.browserSessions.release(page.id)}>{t(NS, "takeover.cancelAgent")}</Item> : null
    },
  })
  // agent 开的、网页里新窗口（target=_blank / rel=noopener / window.open / 中键点击）开的：给它在右侧标签页区新开一个标签（紧挨着当前标签）。
  // 窗口刚连上补开的（restore）只补标签：不抢焦点、不替用户展开右侧栏。
  ctx.on("browser/page-opened", (page, { activate, restore }) => {
    const groupId = page.conversationId || ctx.tabs.getFocusedGroup() || ""
    if (!groupId) return
    ctx.tabs.ensureGroup(groupId)
    if (!restore) {
      ctx.tabs.setPaneOpen(true)
      if (!ctx.tabs.getLayout().fits) {
        ctx.tabs.setPeek(true)
      }
    }
    ctx.tabs.open(groupId, "browser", {
      key: page.id,
      params: { pageId: page.id },
      activate,
    })
  })
  ctx.on("browser/page-closed", (closedPageId, closedPage) => {
    closeTabsForClosedPage(ctx.tabs, closedPageId, closedPage?.conversationId)
  })
  // 定制与扩展 → 扩展 → 浏览器
  ctx.ui.contribute<SettingsPageEntry>(settingsPagesList(SETTINGS_DIALOG_IDS.extensions), {
    id: "browser",
    group: "extensions",
    order: 20,
    label: () => t(NS, "title"),
    icon: GlobeIcon,
    description: () => t(NS, "page.description"),
    mode: "scroll",
    render: () => <BrowserSettingsPage />,
  })
}
