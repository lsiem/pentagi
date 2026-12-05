export const VIEWPORT = { height: 800, width: 1280 } as const;

// The canvas is drawn with object-fit: contain, so the image fills one axis of rect and is
// centred on the other; a point on the bars outside the image maps to nothing unless clamp asks
// for the nearest edge instead.
export function toViewport(
    clientX: number,
    clientY: number,
    rect: DOMRect,
    { clamp = false } = {},
): null | { x: number; y: number } {
    const scale = Math.min(rect.width / VIEWPORT.width, rect.height / VIEWPORT.height);

    if (!(scale > 0)) {
        return null;
    }

    const offsetX = (rect.width - VIEWPORT.width * scale) / 2;
    const offsetY = (rect.height - VIEWPORT.height * scale) / 2;
    const x = (clientX - rect.left - offsetX) / scale;
    const y = (clientY - rect.top - offsetY) / scale;

    if (clamp) {
        return { x: Math.min(Math.max(x, 0), VIEWPORT.width), y: Math.min(Math.max(y, 0), VIEWPORT.height) };
    }

    if (x < 0 || y < 0 || x > VIEWPORT.width || y > VIEWPORT.height) {
        return null;
    }

    return { x, y };
}
