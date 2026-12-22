// 网页会话服务：连本插件的后端（真实 Chromium），也能用别的机器上的浏览器。

import { GlobeIcon } from "lucide-react"
import type { Context } from "@vantaloom/workbench-kernel"

import { registerMessages } from "@vantaloom/plugin-sdk/shared/i18n"

import { BROWSER_SESSIONS_SERVICE } from "./api"
import { MESSAGES, NS } from "./i18n"
import { BrowserSessionsServiceImpl } from "./service/browser-sessions-service"

export const inject = ["shell", "tabs", "ui", "conversations", "backend", "machines"]
export const provides = [BROWSER_SESSIONS_SERVICE]

export function apply(ctx: Context): void {
  ctx.effect(() => registerMessages(NS, MESSAGES, "builtin.browser-sessions"))
  new BrowserSessionsServiceImpl(ctx, (_conversationId, subject, body) => {
    ctx.shell.record("browser", `${subject}: ${body}`)
  })
}
