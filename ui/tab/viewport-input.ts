import * as React from "react"

import { MODIFIER } from "../sessions/api"

import { ClickCountTracker, MULTI_CLICK_RADIUS_PX, MULTI_CLICK_WINDOW_MS } from "./click-tracker"

export { ClickCountTracker, MULTI_CLICK_RADIUS_PX, MULTI_CLICK_WINDOW_MS }

export function modifiersOf(event: { altKey: boolean; ctrlKey: boolean; metaKey: boolean; shiftKey: boolean }): number {
  return (
    (event.altKey ? MODIFIER.alt : 0) |
    (event.ctrlKey ? MODIFIER.ctrl : 0) |
    (event.metaKey ? MODIFIER.meta : 0) |
    (event.shiftKey ? MODIFIER.shift : 0)
  )
}

export const BUTTONS = ["left", "middle", "right"] as const

/** 拖宽时视口尺寸每帧都在变：最多隔这么久告诉服务一次（远端要整页重排、重出画面），停下来再补最后一次。 */
export const VIEWPORT_THROTTLE_MS = 120

/** 关掉的 ImageBitmap（网页关了、换了机器）宽高是 0，不能再画。 */
export function isClosedBitmap(image: CanvasImageSource): boolean {
  return typeof ImageBitmap !== "undefined" && image instanceof ImageBitmap && image.width === 0
}

/** 当前的 devicePixelRatio，变了（换屏、缩放）就更新。 */
export function useDevicePixelRatio(): number {
  const [dpr, setDpr] = React.useState(() => (typeof window === "undefined" ? 1 : window.devicePixelRatio || 1))
  React.useEffect(() => {
    const query = window.matchMedia(`(resolution: ${dpr}dppx)`)
    const update = () => setDpr(window.devicePixelRatio || 1)
    query.addEventListener("change", update, { once: true })
    return () => query.removeEventListener("change", update)
  }, [dpr])
  return dpr
}
