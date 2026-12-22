// 网页输入队列（规格 L52）：一次一个、连续输入合并、离散输入保序。

import assert from "node:assert/strict"
import { test } from "node:test"

import type { BrowserInput } from "../api.ts"
import { PageInputQueue } from "./input-queue.ts"

/** 记下发出的输入；每个发出去的输入要手动 finish 才算回来。 */
function recorder() {
  const sent: BrowserInput[] = []
  const pending: Array<() => void> = []
  const queue = new PageInputQueue(
    (input) =>
      new Promise<void>((resolve) => {
        sent.push(input)
        pending.push(resolve)
      }),
    (_input, err) => assert.fail(String(err))
  )
  const finish = async () => {
    pending.shift()?.()
    await new Promise((r) => setTimeout(r, 0))
  }
  return { queue, sent, finish }
}

const wheel = (deltaY: number, x = 10, modifiers = 0): BrowserInput => ({ type: "wheel", x, y: 20, deltaX: 0, deltaY, modifiers })
const move = (x: number, button: "none" | "left" = "none"): BrowserInput => ({
  type: "mouse",
  action: "move",
  x,
  y: 5,
  button,
  clickCount: 0,
  modifiers: 0,
})
const down: BrowserInput = { type: "mouse", action: "down", x: 1, y: 2, button: "left", clickCount: 1, modifiers: 0 }
const key = (k: string): BrowserInput => ({ type: "key", action: "down", key: k, code: k, modifiers: 0 })

test("一次只发一个；在路上时来的滚轮合并成一个，增量相加、位置取最新", async () => {
  const { queue, sent, finish } = recorder()
  queue.push(wheel(20))
  for (let i = 0; i < 50; i++) queue.push(wheel(20, 100 + i))
  assert.equal(sent.length, 1)
  assert.equal(queue.waiting, 1, "排队的只有一个合并后的滚轮")
  await finish()
  assert.equal(sent.length, 2)
  assert.deepEqual(sent[1], { type: "wheel", x: 149, y: 20, deltaX: 0, deltaY: 1000, modifiers: 0 })
  await finish()
  assert.equal(queue.waiting, 0)
})

test("修饰键不同的滚轮不合并（Ctrl + 滚轮是另一回事）", async () => {
  const { queue, sent, finish } = recorder()
  queue.push(wheel(10))
  queue.push(wheel(10))
  queue.push(wheel(10, 10, 2))
  queue.push(wheel(10, 10, 2))
  queue.push(wheel(10)) // 不越过 Ctrl 滚轮并进前面的普通滚轮
  assert.equal(queue.waiting, 3)
  await finish()
  await finish()
  await finish()
  assert.deepEqual(
    sent.map((s) => (s.type === "wheel" ? [s.deltaY, s.modifiers] : null)),
    [
      [10, 0],
      [10, 0],
      [20, 2],
      [10, 0],
    ]
  )
})

test("指针移动只留最新位置；按着键的移动不和没按的合并", async () => {
  const { queue, sent, finish } = recorder()
  queue.push(move(1))
  queue.push(move(2))
  queue.push(move(3))
  queue.push(move(4, "left"))
  queue.push(move(5, "left"))
  queue.push(move(6)) // 不越过按着键的移动
  for (let i = 0; i < 4; i++) await finish()
  assert.deepEqual(
    sent.map((s) => (s.type === "mouse" ? [s.x, s.button] : null)),
    [
      [1, "none"],
      [3, "none"],
      [5, "left"],
      [6, "none"],
    ]
  )
})

test("离散输入保序：不越过它合并，之前的滚轮先发", async () => {
  const { queue, sent, finish } = recorder()
  queue.push(key("a")) // 在路上
  queue.push(wheel(20))
  queue.push(down)
  queue.push(wheel(30)) // 不能并进点击之前的那个滚轮
  queue.push(key("b"))
  queue.push(key("c"))
  for (let i = 0; i < 6; i++) await finish()
  assert.deepEqual(
    sent.map((s) => (s.type === "wheel" ? `wheel ${s.deltaY}` : s.type === "key" ? `key ${s.key}` : `${s.type} ${"action" in s ? s.action : ""}`)),
    ["key a", "wheel 20", "mouse down", "wheel 30", "key b", "key c"]
  )
})

test("idle：之前的输入都回来了才 resolve", async () => {
  const { queue, finish } = recorder()
  await queue.idle()
  queue.push(key("a"))
  queue.push(key("b"))
  let done = false
  void queue.idle().then(() => {
    done = true
  })
  await finish()
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(done, false, "b 还没回来")
  await finish()
  await new Promise((r) => setTimeout(r, 0))
  assert.equal(done, true)
})

test("发送失败交给 onError，接着发下一个", async () => {
  const sent: BrowserInput[] = []
  const failed: string[] = []
  let calls = 0
  const queue = new PageInputQueue(
    async (input) => {
      sent.push(input)
      calls++
      if (calls === 1) throw new Error("boom")
    },
    (input, err) => failed.push(`${input.type}: ${(err as Error).message}`)
  )
  queue.push(key("a"))
  queue.push(key("b"))
  await new Promise((r) => setTimeout(r, 10))
  assert.equal(sent.length, 2)
  assert.deepEqual(failed, ["key: boom"])
})
