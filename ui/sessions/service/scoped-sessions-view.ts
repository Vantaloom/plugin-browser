import type { BrowserNode, BrowserOpenOptions, BrowserSessionsService, BrowserSettings } from "../api"

/**
 * Machine-scoped `BrowserSessionsService` view for `cleanNodeId !== "local"`.
 * Routes settings, shares, suggestions, kernel queries, and default `open` calls
 * to `cleanNodeId` so `BrowserSettingsPage` under `SettingsMachineBar` reads and mutates
 * the selected remote machine's browser configuration.
 */
export function createScopedBrowserSessionsView(
  root: BrowserSessionsService,
  cleanNodeId: string
): BrowserSessionsService {
  let scopedNodesCache: { from: readonly BrowserNode[] | undefined; list: readonly BrowserNode[] } = {
    from: undefined,
    list: [],
  }

  return {
    forNode: (id: string) => (root.forNode ? root.forNode(id) : root),
    subscribe: root.subscribe,
    nodes: () => {
      const all = root.nodes()
      if (all !== scopedNodesCache.from) {
        const hit = all.filter((n) => n.id === cleanNodeId)
        scopedNodesCache = {
          from: all,
          list:
            hit.length > 0
              ? hit
              : [{ id: cleanNodeId, name: cleanNodeId, local: false, online: true }],
        }
      }
      return scopedNodesCache.list
    },
    kernel: (nodeId?: string) => root.kernel(nodeId || cleanNodeId),
    prepareKernel: (nodeId?: string) => root.prepareKernel(nodeId || cleanNodeId),
    cancelKernelDownload: (nodeId?: string) => root.cancelKernelDownload(nodeId || cleanNodeId),
    get: root.get,
    open: (conversationId: string, options?: BrowserOpenOptions) =>
      root.open(conversationId, { ...options, nodeId: options?.nodeId ?? cleanNodeId }),
    close: root.close,
    navigate: root.navigate,
    back: root.back,
    forward: root.forward,
    reload: root.reload,
    stop: root.stop,
    setZoom: root.setZoom,
    moveToNode: root.moveToNode,
    setViewport: root.setViewport,
    setVisible: root.setVisible,
    onFrame: root.onFrame,
    onPageEvent: root.onPageEvent,
    input: root.input,
    inspectPoint: root.inspectPoint,
    answerPopup: root.answerPopup,
    transportStats: root.transportStats,
    find: root.find,
    stopFind: root.stopFind,
    copySelection: root.copySelection,
    takeOver: root.takeOver,
    handBack: root.handBack,
    release: root.release,
    shares: (conversationId?: string, nodeId?: string) =>
      root.shares(conversationId, nodeId ?? cleanNodeId),
    share: (conversationId: string, site: string, nodeId?: string) =>
      root.share(conversationId, site, nodeId ?? cleanNodeId),
    revokeShare: (shareId: string, nodeId?: string) =>
      root.revokeShare(shareId, nodeId ?? cleanNodeId),
    settings: (nodeId?: string) => root.settings(nodeId ?? cleanNodeId),
    updateSettings: (patch: Partial<BrowserSettings>, nodeId?: string) =>
      root.updateSettings(patch, nodeId ?? cleanNodeId),
    downloads: root.downloads,
    cancelDownload: root.cancelDownload,
    suggestions: (conversationId: string, text: string, nodeId?: string) =>
      root.suggestions(conversationId, text, nodeId ?? cleanNodeId),
  }
}
