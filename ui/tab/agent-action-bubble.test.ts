// agent 光标旁的气泡：浏览器工具只给对象，句子按用户的语言拼（规格 L19 U2）。

import assert from "node:assert/strict"
import { test } from "node:test"

import { registerMessages, setLocale } from "@vantaloom/plugin-sdk/shared/i18n"

import { agentActionBubble } from "./agent-action-bubble.ts"
import { MESSAGES, NS } from "./i18n.ts"

test("气泡：点击 / 输入 / 按键 / 选择带对象，坐标点击只说点击", () => {
  const unreg = registerMessages(NS, MESSAGES, "test.tab-browser")
  setLocale("zh")
  try {
    const at = { id: "a", x: 1, y: 2 }
    assert.equal(agentActionBubble({ ...at, type: "click", label: "登录" }), "点击「登录」")
    assert.equal(agentActionBubble({ ...at, type: "type", label: "a@b.c" }), "输入「a@b.c」")
    assert.equal(agentActionBubble({ ...at, type: "key", label: "Enter" }), "按 Enter")
    assert.equal(agentActionBubble({ ...at, type: "select", label: "Pro" }), "选择「Pro」")
    assert.equal(agentActionBubble({ ...at, type: "move", label: "保存" }), "指向「保存」")
    assert.equal(agentActionBubble({ ...at, type: "click" }), "点击")
    assert.equal(agentActionBubble({ ...at, type: "move" }), "")
    setLocale("en")
    assert.equal(agentActionBubble({ ...at, type: "click", label: "Sign in" }), "Click “Sign in”")
  } finally {
    setLocale("zh")
    unreg()
  }
})
