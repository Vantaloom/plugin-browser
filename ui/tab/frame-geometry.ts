// 网页画面在 canvas 上的几何（L48）：画布位图 = 它在屏幕上占的设备像素，帧按设备像素出、1:1 贴在左上角，
// 中间不经过任何缩放——字才和原生窗口一样锐利。
//
//   · 画布的设备像素取 ResizeObserver 的 devicePixelContentBoxSize（浏览器已经按像素格对齐算好）；
//     没有这一项的浏览器（Safari）用 CSS 尺寸 × dpr 四舍五入；
//   · 报给服务的视口 = 设备像素 ÷ dpr（CSS 像素，服务那边取整）；
//   · 帧的密度和本地 dpr 一样（整帧算下来差不到一个设备像素）就原样画；不一样（换屏途中还在路上的旧帧）按比例画，
//     下一帧就对了。两种情况下网页的 1 CSS 像素都落在画布的 1 CSS 像素上，指针坐标不用换算。

export interface PixelSize {
  width: number
  height: number
}

interface ResizeEntryLike {
  contentRect: { width: number; height: number }
  devicePixelContentBoxSize?: ReadonlyArray<{ inlineSize: number; blockSize: number }>
}

/** 这个浏览器的 ResizeObserver 能不能直接给设备像素尺寸。 */
export function supportsDevicePixelContentBox(): boolean {
  return typeof ResizeObserverEntry !== "undefined" && "devicePixelContentBoxSize" in ResizeObserverEntry.prototype
}

/** 画布在屏幕上占的设备像素。 */
export function canvasDeviceSize(entry: ResizeEntryLike, dpr: number): PixelSize {
  const box = entry.devicePixelContentBoxSize?.[0]
  if (box) return { width: Math.round(box.inlineSize), height: Math.round(box.blockSize) }
  return { width: Math.round(entry.contentRect.width * dpr), height: Math.round(entry.contentRect.height * dpr) }
}

/** 报给服务的视口：CSS 像素（可带小数）+ dpr。 */
export function viewportForDevice(size: PixelSize, dpr: number): { width: number; height: number; dpr: number } {
  return { width: size.width / dpr, height: size.height / dpr, dpr }
}

/** 一帧画到画布上的尺寸（设备像素，从左上角起）。 */
export function frameDrawSize(frame: { width: number; height: number; dpr: number }, dpr: number): PixelSize {
  const scale = dpr / frame.dpr
  const width = frame.width * scale
  const height = frame.height * scale
  if (Math.abs(width - frame.width) < 1 && Math.abs(height - frame.height) < 1) {
    return { width: frame.width, height: frame.height }
  }
  return { width: Math.round(width), height: Math.round(height) }
}
