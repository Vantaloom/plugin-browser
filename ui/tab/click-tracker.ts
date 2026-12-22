export const MULTI_CLICK_WINDOW_MS = 400
export const MULTI_CLICK_RADIUS_PX = 6

/**
 * Tracks consecutive pointer downs on `<canvas>` to synthesize reliable 1/2/3 `clickCount`
 * for CDP `Input.dispatchMouseEvent`. Browser `PointerEvent.detail` is often `0` on `pointerdown`,
 * which previously broke double-click word selection and triple-click paragraph selection.
 */
export class ClickCountTracker {
  private lastButton = -1
  private lastX = 0
  private lastY = 0
  private lastAtMs = -Infinity
  private currentCount = 1

  recordDown(button: number, x: number, y: number, nowMs = Date.now()): number {
    const dt = nowMs - this.lastAtMs
    const dist = Math.hypot(x - this.lastX, y - this.lastY)
    if (button === this.lastButton && dt >= 0 && dt <= MULTI_CLICK_WINDOW_MS && dist <= MULTI_CLICK_RADIUS_PX) {
      this.currentCount = (this.currentCount % 3) + 1
    } else {
      this.currentCount = 1
    }
    this.lastButton = button
    this.lastX = x
    this.lastY = y
    this.lastAtMs = nowMs
    return this.currentCount
  }

  recordUp(button: number): number {
    return button === this.lastButton ? this.currentCount : 1
  }

  reset(): void {
    this.lastButton = -1
    this.lastAtMs = -Infinity
    this.currentCount = 1
  }
}
