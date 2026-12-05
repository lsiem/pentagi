import { describe, expect, it } from 'vitest';

import { toViewport } from './browser-coordinates';

const rect = (w: number, h: number, left = 0, top = 0) => ({ height: h, left, top, width: w }) as DOMRect;

describe('toViewport', () => {
    it('maps the centre of an unscaled canvas', () => {
        expect(toViewport(640, 400, rect(1280, 800))).toEqual({ x: 640, y: 400 });
    });

    it('scales a half-size canvas', () => {
        expect(toViewport(320, 200, rect(640, 400))).toEqual({ x: 640, y: 400 });
    });

    it('accounts for letterbox bars on a wide container', () => {
        expect(toViewport(160, 0, rect(1600, 800))).toEqual({ x: 0, y: 0 });
        expect(toViewport(80, 100, rect(1600, 800))).toBeNull();
    });

    it('accounts for letterbox bars on a tall container', () => {
        expect(toViewport(0, 200, rect(1280, 1200))).toEqual({ x: 0, y: 0 });
        expect(toViewport(640, 1100, rect(1280, 1200))).toBeNull();
    });

    it('subtracts the canvas offset', () => {
        expect(toViewport(110, 60, rect(1280, 800, 100, 50))).toEqual({ x: 10, y: 10 });
    });
});
