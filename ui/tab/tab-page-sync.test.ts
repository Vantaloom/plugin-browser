import assert from "node:assert/strict"
import test from "node:test"

import type { TabGroupSnapshot, TabInstance } from "@vantaloom/workbench-kernel"

import {
  claimTabOwner,
  closeTabsForClosedPage,
  releaseTab,
  resetBrowserTabOwners,
  shouldSpawnTabPage,
} from "./tab-page-sync"

test("shouldSpawnTabPage: opens page only for brand-new or duplicated tab, never respawning blank page when closed", () => {
  resetBrowserTabOwners()

  // 1. Brand-new browser tab opened from '+' launcher (no wanted pageId)
  assert.equal(
    shouldSpawnTabPage({ wanted: undefined, hasPage: false, ownerTabId: undefined, tabId: "tab-new" }),
    true
  )

  // 2. Normal bound tab whose page is alive
  claimTabOwner("page-1", "tab-1")
  assert.equal(
    shouldSpawnTabPage({ wanted: "page-1", hasPage: true, ownerTabId: "tab-1", tabId: "tab-1" }),
    false
  )

  // 3. Duplicated tab pointing to an alive page already owned by tab-1
  assert.equal(
    shouldSpawnTabPage({ wanted: "page-1", hasPage: true, ownerTabId: "tab-1", tabId: "tab-dup" }),
    true
  )

  // 4. Tab whose page was closed on the backend (hasPage === false): MUST NOT spawn a blank NewTabScreen page!
  assert.equal(
    shouldSpawnTabPage({ wanted: "page-1", hasPage: false, ownerTabId: "tab-1", tabId: "tab-1" }),
    false
  )
  assert.equal(
    shouldSpawnTabPage({ wanted: "page-pop-11", hasPage: false, ownerTabId: undefined, tabId: "tab-pop" }),
    false
  )
})

test("closeTabsForClosedPage: closes matching browser tabs across both active and inactive conversation tab groups", () => {
  resetBrowserTabOwners()

  const groups = new Map<string, TabInstance[]>([
    [
      "conv-active",
      [
        { id: "t-file", kind: "file", params: { path: "README.md" } },
        { id: "t-brw-keep", kind: "browser", params: { pageId: "page-keep" } },
      ],
    ],
    [
      "conv-background",
      [
        { id: "t-brw-ghost", kind: "browser", params: { pageId: "page-agent-closed" } },
        { id: "t-brw-other", kind: "browser", params: { pageId: "page-other" } },
      ],
    ],
  ])
  claimTabOwner("page-agent-closed", "t-brw-ghost")

  const closedCalls: Array<{ groupId: string; tabId: string; releasedBeforeClose: boolean }> = []
  const fakeTabs = {
    getGroupIds: () => [...groups.keys()],
    getGroup: (groupId: string): TabGroupSnapshot => ({
      tabs: [...(groups.get(groupId) ?? [])],
      activeId: null,
    }),
    close: (groupId: string, tabId: string) => {
      const list = groups.get(groupId) ?? []
      const tab = list.find((item) => item.id === tabId)
      // Verify releaseTab was already called before tabs.close so onClose won't re-send closeBrowserPage RPC
      const releasedId = tab ? releaseTab(tab) : undefined
      closedCalls.push({ groupId, tabId, releasedBeforeClose: releasedId === undefined })
      groups.set(
        groupId,
        list.filter((item) => item.id !== tabId)
      )
    },
  }

  const count = closeTabsForClosedPage(fakeTabs, "page-agent-closed", "conv-active")
  assert.equal(count, 1)
  assert.deepEqual(closedCalls, [
    { groupId: "conv-background", tabId: "t-brw-ghost", releasedBeforeClose: true },
  ])
  assert.equal(groups.get("conv-background")?.length, 1)
  assert.equal(groups.get("conv-background")?.[0]?.id, "t-brw-other")
})
