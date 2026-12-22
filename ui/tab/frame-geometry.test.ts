// 网页画面的几何（规格 L48）：位图 = 设备像素，同密度的帧 1:1 不缩放。

import assert from "node:assert/strict"
import { test } from "node:test"

import { canvasDeviceSize, frameDrawSize, viewportForDevice } from "./frame-geometry.ts"

test("画布设备像素：优先用浏览器按像素格对齐算好的尺寸", () => {
  // 浏览器按画布在屏幕上的位置对齐像素格，结果可以和 CSS × dpr 的取整不同（812.5 × 1.5 = 1218.75），以它为准。
  assert.deepEqual(
    canvasDeviceSize({ contentRect: { width: 812.5, height: 500.25 }, devicePixelContentBoxSize: [{ inlineSize: 1218, blockSize: 751 }] }, 1.5),
    { width: 1218, height: 751 }
  )
  // 没有 devicePixelContentBoxSize（Safari）：CSS × dpr 四舍五入。
  assert.deepEqual(canvasDeviceSize({ contentRect: { width: 812.67, height: 500.33 } }, 1.5), { width: 1219, height: 750 })
  assert.deepEqual(canvasDeviceSize({ contentRect: { width: 640, height: 400 } }, 2), { width: 1280, height: 800 })
})

test("报给服务的视口 = 设备像素 ÷ dpr", () => {
  assert.deepEqual(viewportForDevice({ width: 1219, height: 750 }, 1.5), { width: 1219 / 1.5, height: 500, dpr: 1.5 })
  assert.deepEqual(viewportForDevice({ width: 1016, height: 625 }, 1.25), { width: 812.8, height: 500, dpr: 1.25 })
})

test("同密度的帧 1:1 画，不重采样", () => {
  for (const dpr of [1, 1.25, 1.5, 1.75, 2, 3]) {
    const frame = { width: Math.floor(813 * dpr), height: Math.floor(500 * dpr), dpr }
    assert.deepEqual(frameDrawSize(frame, dpr), { width: frame.width, height: frame.height }, `dpr ${dpr}`)
  }
  // 浏览器报的 dpr 带浮点尾巴（Chrome 110% 缩放：1.100000023841858）也算同密度。
  assert.deepEqual(frameDrawSize({ width: 1100, height: 770, dpr: 1.1 }, 1.100000023841858), { width: 1100, height: 770 })
})

test("换屏途中的旧帧按比例画，网页的 1 CSS 像素仍落在 1 CSS 像素上", () => {
  // 1.5 倍屏上出的帧，窗口已经拖到 1 倍屏：813 CSS 宽 → 画 813 设备像素。
  assert.deepEqual(frameDrawSize({ width: 1219, height: 750, dpr: 1.5 }, 1), { width: 813, height: 500 })
  // 反过来：1 倍的帧到了 2 倍屏上。
  assert.deepEqual(frameDrawSize({ width: 813, height: 500, dpr: 1 }, 2), { width: 1626, height: 1000 })
})
