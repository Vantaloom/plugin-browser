import assert from "node:assert/strict"
import test from "node:test"

import { BrowserFrameTelemetry, TELEMETRY_WINDOW_MS } from "./frame-telemetry"

test("BrowserFrameTelemetry: computes rolling byte throughput, FPS, drop rate, RTT, and decays cleanly at rest", () => {
  const tel = new BrowserFrameTelemetry()

  // Before any frame arrives
  const empty = tel.snapshot("page-1", 1000)
  assert.equal(empty.hasReceivedFrame, false)
  assert.equal(empty.bytesPerSecond, 0)
  assert.equal(empty.fps, 0)

  // Stream 10 JPEG frames over 1000ms (each 20 KB), with 12 source frames and 2 dropped frames
  for (let i = 0; i < 10; i++) {
    tel.recordFrame(
      {
        pageId: "page-1",
        byteLength: 20_000,
        mimeType: "image/jpeg",
        sourceFramesTotal: i + 1 + (i >= 5 ? 2 : 0),
        droppedFramesTotal: i >= 5 ? 2 : 0,
        lastAckRttMs: 6,
      },
      1000 + i * 100
    )
  }

  const active = tel.snapshot("page-1", 2000)
  assert.equal(active.hasReceivedFrame, true)
  assert.equal(active.lastMimeType, "image/jpeg")
  assert.equal(active.bytesPerSecond, 200_000)
  assert.equal(active.fps, 10)
  assert.equal(active.rttMs, 6)
  // 2 dropped out of 12 source frames = 16.7%
  assert.equal(active.dropRatePercent, 16.7)

  // Lossless PNG keyframe arrives when page settles at 2220ms
  tel.recordFrame(
    {
      pageId: "page-1",
      byteLength: 80_000,
      mimeType: "image/png",
      sourceFramesTotal: 13,
      droppedFramesTotal: 2,
      lastAckRttMs: 5,
    },
    2220
  )

  // After rolling window expires (at rest), throughput and FPS decay to 0 while preserving lossless state & RTT
  const resting = tel.snapshot("page-1", 2220 + TELEMETRY_WINDOW_MS + 100)
  assert.equal(resting.hasReceivedFrame, true)
  assert.equal(resting.lastMimeType, "image/png")
  assert.equal(resting.bytesPerSecond, 0)
  assert.equal(resting.fps, 0)
  assert.equal(resting.rttMs, 5)
  assert.ok(resting.dropRatePercent > 0)
})
