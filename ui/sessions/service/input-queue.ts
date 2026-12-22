// 一个网页的输入队列（规格 L52）：一次只发一个，回来再发下一个；排着还没发的连续输入（滚轮、指针移动）跟新来的合并——
// 滚轮增量相加、位置取最新，移动只留最新位置——所以队列长不了，滚得再久延迟也只封顶在一次往返左右。
// 按下 / 抬起 / 按键 / 文字 / 移出是离散输入，原样排队：网页收到的先后就是用户操作的先后（之前的连续输入先发）。
// 原来每个滚轮事件各发一个、前一个回来才发下一个，输入来得比回得快时越排越长，延迟随滚动时长一直涨。

import type { BrowserInput } from "../api"

type ContinuousKind = "wheel" | "move"

function continuousKind(input: BrowserInput): ContinuousKind | null {
  if (input.type === "wheel") return "wheel"
  if (input.type === "mouse" && input.action === "move") return "move"
  return null
}

/** 能不能把 next 并进排着的 queued：同一种连续输入，修饰键（和移动时按着的键）一样。 */
function mergeable(queued: BrowserInput, next: BrowserInput): boolean {
  if (queued.type === "wheel" && next.type === "wheel") return queued.modifiers === next.modifiers
  if (queued.type === "mouse" && next.type === "mouse") {
    return queued.action === "move" && next.action === "move" && queued.modifiers === next.modifiers && queued.button === next.button
  }
  return false
}

function merge(queued: BrowserInput, next: BrowserInput): BrowserInput {
  if (queued.type === "wheel" && next.type === "wheel") {
    return { ...next, deltaX: queued.deltaX + next.deltaX, deltaY: queued.deltaY + next.deltaY }
  }
  return next
}

export class PageInputQueue {
  private readonly items: BrowserInput[] = []
  private busy = false
  private idleWaiters: Array<() => void> = []
  private readonly send: (input: BrowserInput) => Promise<void>
  private readonly onError: (input: BrowserInput, err: unknown) => void

  /** send 发出一个输入，网页处理完时 resolve、失败时 reject（交给 onError，队列接着发下一个）。 */
  constructor(send: (input: BrowserInput) => Promise<void>, onError: (input: BrowserInput, err: unknown) => void) {
    this.send = send
    this.onError = onError
  }

  /** 排着、还没发出去的输入数。 */
  get waiting(): number {
    return this.items.length
  }

  /** 之前的输入都发完（并回来）时 resolve：读网页状态的调用（复制选区、指针下是什么）排在用户先做的操作后面。 */
  idle(): Promise<void> {
    if (!this.busy && this.items.length === 0) return Promise.resolve()
    return new Promise((resolve) => this.idleWaiters.push(resolve))
  }

  push(input: BrowserInput): void {
    const kind = continuousKind(input)
    if (kind) {
      // 往回找同种的连续输入，碰到离散输入就停（不能越过它，先后会乱）。
      for (let i = this.items.length - 1; i >= 0; i--) {
        const queued = this.items[i]!
        const queuedKind = continuousKind(queued)
        if (!queuedKind) break
        if (queuedKind !== kind) continue
        // 同种里最新的那个合不了（修饰键 / 按键不同）就排在它后面：越过它合并会打乱先后。
        if (!mergeable(queued, input)) break
        this.items[i] = merge(queued, input)
        return
      }
    }
    this.items.push(input)
    this.pump()
  }

  private pump(): void {
    if (this.busy) return
    const next = this.items.shift()
    if (!next) {
      const waiters = this.idleWaiters
      this.idleWaiters = []
      for (const resolve of waiters) resolve()
      return
    }
    this.busy = true
    const done = () => {
      this.busy = false
      this.pump()
    }
    this.send(next).then(done, (err: unknown) => {
      this.onError(next, err)
      done()
    })
  }
}
