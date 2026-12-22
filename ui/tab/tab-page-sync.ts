import type { TabGroupSnapshot, TabInstance } from "@vantaloom/workbench-kernel"

/** 哪个标签占着哪个网页：右键「复制标签页」会让两张标签指着同一个网页，后来的那张另开一个同样网址的。 */
const owners = new Map<string, string>()
/** 标签正在开的网页（开发模式下 effect 会跑两遍：第二遍用同一个）。 */
const creating = new Map<string, string>()
/** 正在因后端 PAGE_CLOSED 被动收起的标签 id：此时 onClose 不应再反向发 closeBrowserPage。 */
const serverClosingTabs = new Set<string>()

export function pageIdOf(tab: TabInstance): string | undefined {
  return typeof tab.params?.pageId === "string" ? tab.params.pageId : undefined
}

export function getTabOwner(pageId: string): string | undefined {
  return owners.get(pageId)
}

export function claimTabOwner(pageId: string, tabId: string): void {
  owners.set(pageId, tabId)
  creating.delete(tabId)
}

export function getCreatingPageId(tabId: string): string | undefined {
  return creating.get(tabId)
}

export function setCreatingPageId(tabId: string, pageId: string): void {
  creating.set(tabId, pageId)
  owners.set(pageId, tabId)
}

/** 标签关掉了：放开它占着的网页，给回要关的那个（指着别的标签的网页或因后端 PAGE_CLOSED 被动收起时不给）。 */
export function releaseTab(tab: TabInstance): string | undefined {
  const id = pageIdOf(tab)
  creating.delete(tab.id)
  if (!id) return undefined
  const owner = owners.get(id)
  if (!owner || owner === tab.id) {
    owners.delete(id)
  }
  if (serverClosingTabs.has(tab.id)) return undefined
  if (owner && owner !== tab.id) return undefined
  return id
}

export function resetBrowserTabOwners(): void {
  owners.clear()
  creating.clear()
  serverClosingTabs.clear()
}

/**
 * 判定一张浏览器标签是否应该主动调 `browserSessions.open(...)` 新建网页：
 * - `!wanted`：用户点 `+` 或「在新标签页中打开」刚创建、尚未绑定 `pageId` 的新标签 -> 新建；
 * - `hasPage && ownerTabId && ownerTabId !== tabId`：用户点「复制标签页」，源网页仍存活且归源标签所有 -> 克隆新建；
 * - 其余情形（已绑定网页且归当前标签，或已绑定的 `wanted` 网页已被后端关闭 / 尚未加载）：**绝不**自动新建空白起始页！
 */
export function shouldSpawnTabPage(params: {
  wanted: string | undefined
  hasPage: boolean
  ownerTabId: string | undefined
  tabId: string
}): boolean {
  if (!params.wanted) return true
  if (params.hasPage && params.ownerTabId && params.ownerTabId !== params.tabId) return true
  return false
}

export interface BrowserTabsCloser {
  getGroupIds(): ReadonlyArray<string>
  getGroup(groupId: string): TabGroupSnapshot
  close(groupId: string, tabId: string): void
}

/**
 * 后端通知某个 `closedPageId` 已销毁时，扫描该网页所属会话及全部会话标签组（含当前未展示的后台会话），
 * 释放占用并关闭所有绑定该 `closedPageId` 的浏览器侧边标签，杜绝变空白页或残留「正在接管」幽灵标签。
 */
export function closeTabsForClosedPage(
  tabs: BrowserTabsCloser,
  closedPageId: string,
  hintConversationId?: string
): number {
  if (!closedPageId) return 0
  const groupIds = new Set<string>()
  if (hintConversationId) groupIds.add(hintConversationId)
  for (const gid of tabs.getGroupIds()) {
    if (gid) groupIds.add(gid)
  }

  let closedCount = 0
  for (const groupId of groupIds) {
    const matching = tabs
      .getGroup(groupId)
      .tabs.filter((tab) => tab.kind === "browser" && pageIdOf(tab) === closedPageId)
    for (const tab of matching) {
      serverClosingTabs.add(tab.id)
      try {
        releaseTab(tab)
        tabs.close(groupId, tab.id)
      } finally {
        serverClosingTabs.delete(tab.id)
      }
      closedCount++
    }
  }
  return closedCount
}
