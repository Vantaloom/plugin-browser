// 浏览器的界面：网页会话服务，和右侧标签页里的「浏览器」标签与设置页。

import type { Context } from "@vantaloom/workbench-kernel"

import * as sessions from "./sessions/index"
import * as tab from "./tab/index"

export const provides = sessions.provides

export function apply(ctx: Context): void {
  ctx.plugin(sessions)
  ctx.plugin(tab)
}
