import type { BrowserAgentAction } from "../sessions/api"
import { t } from "@vantaloom/plugin-sdk/shared/i18n"

import { NS } from "./i18n"

/**
 * agent 光标旁气泡的那句话：动作 + 对象。浏览器插件的工具只给对象（元素名、输入的字、按的键、选中的项），
 * 句子按用户的语言在这里拼；坐标点击没有对象，只说「点击」。
 */
export function agentActionBubble(action: BrowserAgentAction): string {
  const target = action.label?.trim()
  if (!target) {
    if (action.type === "click") return t(NS, "agentAction.clickHere")
    if (action.type === "scroll") return t(NS, "agentAction.scrollHere")
    return ""
  }
  return t(NS, `agentAction.${action.type}`, { target })
}
