import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useBrowserSocket } from './use-browser-socket';

class StubSocket {
    static instances: StubSocket[] = [];
    static readonly OPEN = 1;
    binaryType = 'blob';
    closed = false;
    onclose: ((event: CloseEvent) => void) | null = null;
    onmessage: ((event: MessageEvent) => void) | null = null;
    onopen: ((event: Event) => void) | null = null;
    readyState = 0;
    sent: string[] = [];

    constructor(readonly url: string) {
        StubSocket.instances.push(this);
    }

    close() {
        this.closed = true;
        this.readyState = 3;
    }

    drop() {
        this.readyState = 3;
        this.onclose?.({ code: 1006 } as CloseEvent);
    }

    open() {
        this.readyState = StubSocket.OPEN;
        this.onopen?.(new Event('open'));
    }

    receive(data: Blob | string) {
        this.onmessage?.({ data } as MessageEvent);
    }

    send(data: string) {
        this.sent.push(data);
    }
}

const latest = () => StubSocket.instances[StubSocket.instances.length - 1]!;

beforeEach(() => {
    StubSocket.instances = [];
    vi.stubGlobal('WebSocket', StubSocket);
});

afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
});

describe('useBrowserSocket', () => {
    it('opens the flow browser socket on the page host', () => {
        renderHook(() => useBrowserSocket('42', true));

        expect(StubSocket.instances).toHaveLength(1);
        expect(latest().url).toBe(`ws://${window.location.host}/api/v1/flows/42/browser/ws`);
    });

    it('uses wss on an https page', () => {
        vi.stubGlobal('location', { host: 'pentagi.example:8443', protocol: 'https:' });

        renderHook(() => useBrowserSocket('42', true));

        expect(latest().url).toBe('wss://pentagi.example:8443/api/v1/flows/42/browser/ws');
    });

    it('opens nothing while disabled or without a flow', () => {
        renderHook(() => useBrowserSocket('42', false));
        renderHook(() => useBrowserSocket(null, true));

        expect(StubSocket.instances).toHaveLength(0);
    });

    it('reports the state message the server sends', () => {
        const { result } = renderHook(() => useBrowserSocket('42', true));

        act(() => {
            latest().open();
            latest().receive(
                JSON.stringify({
                    active: true,
                    controller: 'Alice',
                    controllerId: 7,
                    helpReason: 'captcha',
                    humanControl: true,
                    title: 'Login',
                    type: 'state',
                    url: 'https://target.example/login',
                    you: false,
                }),
            );
        });

        expect(result.current.connected).toBe(true);
        expect(result.current.state).toEqual({
            active: true,
            controller: 'Alice',
            controllerId: 7,
            helpReason: 'captcha',
            humanControl: true,
            title: 'Login',
            url: 'https://target.example/login',
            you: false,
        });
    });

    it('reports the error message the server sends', () => {
        const { result } = renderHook(() => useBrowserSocket('42', true));

        act(() => {
            latest().open();
            latest().receive(JSON.stringify({ message: 'another user is in control', type: 'error' }));
        });

        expect(result.current.error).toBe('another user is in control');
    });

    it('hands binary frames to every frame handler until it unsubscribes', () => {
        const { result } = renderHook(() => useBrowserSocket('42', true));
        const first = vi.fn();
        const second = vi.fn();
        const frame = new Blob(['jpeg']);

        const unsubscribe = result.current.onFrame(first);
        result.current.onFrame(second);
        act(() => {
            latest().open();
            latest().receive(frame);
        });
        unsubscribe();
        act(() => latest().receive(new Blob(['later'])));

        expect(first).toHaveBeenCalledTimes(1);
        expect(first).toHaveBeenCalledWith(frame);
        expect(second).toHaveBeenCalledTimes(2);
    });

    it('drops a message sent before the socket opens', () => {
        const { result } = renderHook(() => useBrowserSocket('42', true));

        result.current.send({ type: 'take' });
        act(() => latest().open());
        result.current.send({ type: 'back' });

        expect(latest().sent).toEqual(['{"type":"back"}']);
    });

    it('closes the socket on unmount without reconnecting', () => {
        vi.useFakeTimers();
        const { unmount } = renderHook(() => useBrowserSocket('42', true));
        const socket = latest();

        act(() => socket.open());
        unmount();
        socket.drop();
        vi.advanceTimersByTime(60_000);

        expect(socket.closed).toBe(true);
        expect(StubSocket.instances).toHaveLength(1);
    });

    it('reconnects after an unexpected close', () => {
        vi.useFakeTimers();
        const { result } = renderHook(() => useBrowserSocket('42', true));

        act(() => {
            latest().open();
            latest().drop();
        });

        expect(result.current.connected).toBe(false);
        expect(StubSocket.instances).toHaveLength(1);

        act(() => {
            vi.advanceTimersByTime(30_000);
        });

        expect(StubSocket.instances).toHaveLength(2);
        expect(latest().url).toBe(`ws://${window.location.host}/api/v1/flows/42/browser/ws`);
    });

    it('reports a connection that closes before it opens and keeps retrying', () => {
        vi.useFakeTimers();
        const { result } = renderHook(() => useBrowserSocket('42', true));

        act(() => latest().drop());

        expect(result.current.error).toBe('Could not connect to the browser view');

        act(() => {
            vi.advanceTimersByTime(1_000);
        });
        act(() => latest().open());

        expect(StubSocket.instances).toHaveLength(2);
        expect(result.current.error).toBeNull();
    });

    it('gives up after five attempts when none has ever opened, and retries on request', () => {
        vi.useFakeTimers();
        const { result } = renderHook(() => useBrowserSocket('42', true));

        for (let failed = 0; failed < 5; failed += 1) {
            act(() => latest().drop());
            act(() => {
                vi.advanceTimersByTime(30_000);
            });
        }

        expect(StubSocket.instances).toHaveLength(5);
        expect(result.current.stopped).toBe(true);
        expect(result.current.error).toBe('Could not connect to the browser view');

        act(() => result.current.retry());

        expect(StubSocket.instances).toHaveLength(6);
        expect(result.current.stopped).toBe(false);

        act(() => latest().open());

        expect(result.current.connected).toBe(true);
        expect(result.current.error).toBeNull();
    });

    it('keeps retrying once a connection has opened', () => {
        vi.useFakeTimers();
        const { result } = renderHook(() => useBrowserSocket('42', true));

        act(() => {
            latest().open();
            latest().receive(JSON.stringify({ active: true, type: 'state' }));
            latest().drop();
        });

        for (let failed = 0; failed < 10; failed += 1) {
            act(() => {
                vi.advanceTimersByTime(30_000);
            });
            act(() => latest().drop());
        }

        act(() => {
            vi.advanceTimersByTime(30_000);
        });

        expect(StubSocket.instances).toHaveLength(12);
        expect(result.current.stopped).toBe(false);
    });
});
