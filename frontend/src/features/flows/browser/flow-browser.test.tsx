import { fireEvent, render, screen } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { BrowserState } from './use-browser-socket';

const socket = vi.hoisted(() => ({
    args: [] as unknown[][],
    connected: true,
    error: null as null | string,
    frames: [] as ((jpeg: Blob) => void)[],
    send: vi.fn(),
    state: null as BrowserState | null,
}));

const viewer = vi.hoisted(() => ({ privileges: [] as string[] }));

vi.mock('./use-browser-socket', () => ({
    useBrowserSocket: (...args: unknown[]) => {
        socket.args.push(args);

        return {
            connected: socket.connected,
            error: socket.error,
            onFrame: (handler: (jpeg: Blob) => void) => {
                socket.frames.push(handler);

                return () => undefined;
            },
            send: socket.send,
            state: socket.state,
        };
    },
}));

vi.mock('@/providers/flow-provider', () => ({ useFlow: () => ({ flowId: '42' }) }));

vi.mock('@/providers/user-provider', () => ({
    useUser: () => ({ authInfo: { privileges: viewer.privileges, user: { id: 3 } } }),
}));

import FlowBrowser from './flow-browser';

const session = (overrides: Partial<BrowserState>): BrowserState => ({
    active: true,
    controllerId: null,
    helpReason: '',
    humanControl: false,
    title: 'Login',
    url: 'https://target.example/login',
    you: false,
    ...overrides,
});

const canvas = () => document.querySelector('canvas')!;

const placeCanvas = () =>
    vi
        .spyOn(canvas(), 'getBoundingClientRect')
        .mockReturnValue({ height: 400, left: 0, top: 0, width: 640 } as DOMRect);

beforeEach(() => {
    socket.args = [];
    socket.connected = true;
    socket.error = null;
    socket.frames = [];
    socket.send.mockReset();
    socket.state = null;
    viewer.privileges = ['flows.view', 'flows.edit'];
});

afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
});

describe('FlowBrowser', () => {
    it('opens the socket of the flow only while active', () => {
        const { rerender } = render(<FlowBrowser active />);
        rerender(<FlowBrowser active={false} />);

        expect(socket.args[0]).toEqual(['42', true]);
        expect(socket.args[socket.args.length - 1]).toEqual(['42', false]);
    });

    it('says so when the agent has opened no browser', () => {
        socket.state = session({ active: false });

        render(<FlowBrowser active />);

        expect(screen.getByText('The agent has not opened a browser in this flow')).toBeInTheDocument();
        expect(canvas()).toBeNull();
    });

    it('says it is connecting until the first state arrives', () => {
        render(<FlowBrowser active />);

        expect(screen.getByText('Connecting to the browser view')).toBeInTheDocument();
        expect(screen.queryByText('The agent has not opened a browser in this flow')).not.toBeInTheDocument();
    });

    it('shows why the view could not connect before any state arrived', () => {
        socket.connected = false;
        socket.error = 'Could not connect to the browser view';

        render(<FlowBrowser active />);

        expect(screen.getByText('Could not connect to the browser view')).toBeInTheDocument();
        expect(screen.queryByText('Connecting to the browser view')).not.toBeInTheDocument();
    });

    it('shows a read-only view while the agent drives', () => {
        socket.state = session({});

        render(<FlowBrowser active />);
        placeCanvas();
        fireEvent.pointerDown(canvas(), { button: 0, clientX: 320, clientY: 200 });
        fireEvent.pointerUp(canvas(), { button: 0, clientX: 320, clientY: 200 });
        fireEvent.keyDown(canvas(), { code: 'KeyA', key: 'a' });

        expect(canvas()).toHaveAttribute('width', '1280');
        expect(canvas()).toHaveAttribute('height', '800');
        expect(screen.getByRole('textbox', { name: 'Address' })).toHaveAttribute('readonly');
        expect(screen.getByRole('textbox', { name: 'Address' })).toHaveValue('https://target.example/login');
        expect(screen.getByRole('button', { name: 'Take control' })).toBeInTheDocument();
        expect(canvas().style.touchAction).toBe('');
        expect(socket.send).not.toHaveBeenCalled();
    });

    it('draws the newest frame over the whole viewport', async () => {
        socket.state = session({});
        const drawImage = vi.fn();
        const decoded: Record<string, (bitmap: ImageBitmap) => void> = {};
        vi.stubGlobal('createImageBitmap', (jpeg: Blob & { name: string }) => {
            return new Promise((resolve) => {
                decoded[jpeg.name] = resolve;
            });
        });
        vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({
            drawImage,
        } as unknown as CanvasRenderingContext2D);
        const bitmap = (name: string) => ({ close: vi.fn(), name }) as unknown as ImageBitmap;
        const older = bitmap('older');
        const newer = bitmap('newer');

        render(<FlowBrowser active />);
        const draw = socket.frames[socket.frames.length - 1]!;
        draw(Object.assign(new Blob(['1']), { name: 'older' }));
        draw(Object.assign(new Blob(['2']), { name: 'newer' }));
        decoded.newer!(newer);
        decoded.older!(older);
        await vi.waitFor(() => expect(older.close).toHaveBeenCalled());

        expect(drawImage.mock.calls).toEqual([[newer, 0, 0, 1280, 800]]);
        expect(newer.close).toHaveBeenCalled();
    });

    it('says so while the socket reconnects', () => {
        socket.connected = false;
        socket.state = session({});

        render(<FlowBrowser active />);

        expect(screen.getByText('Connection lost, reconnecting')).toBeInTheDocument();
    });

    it('offers no takeover to a viewer who may not edit the flow', () => {
        viewer.privileges = ['flows.view'];
        socket.state = session({});

        render(<FlowBrowser active />);

        expect(screen.queryByRole('button', { name: 'Take control' })).not.toBeInTheDocument();
    });

    it('shows the help request and takes control on request', async () => {
        socket.state = session({ helpReason: 'Solve the captcha on the login page' });

        render(<FlowBrowser active />);
        await userEvent.click(screen.getByRole('button', { name: 'Take control' }));

        expect(screen.getByText('Agent needs help')).toBeInTheDocument();
        expect(screen.getByText('Solve the captcha on the login page')).toBeInTheDocument();
        expect(socket.send).toHaveBeenCalledWith({ type: 'take' });
    });

    describe('in control', () => {
        beforeEach(() => {
            socket.state = session({ controllerId: 3, humanControl: true, you: true });
        });

        it('hands control back with the typed note', async () => {
            render(<FlowBrowser active />);
            await userEvent.type(screen.getByRole('textbox', { name: 'Note for the agent' }), 'done');
            await userEvent.click(screen.getByRole('button', { name: 'Hand back to agent' }));

            expect(screen.getByText('You are driving')).toBeInTheDocument();
            expect(socket.send).toHaveBeenCalledWith({ note: 'done', type: 'release' });
        });

        it('forwards a click in page coordinates', () => {
            render(<FlowBrowser active />);
            placeCanvas();
            fireEvent.pointerDown(canvas(), { button: 0, clientX: 320, clientY: 200 });
            fireEvent.pointerUp(canvas(), { button: 0, clientX: 320, clientY: 200 });

            expect(socket.send.mock.calls).toEqual([
                [{ action: 'down', button: 'left', type: 'mouse', x: 640, y: 400 }],
                [{ action: 'up', button: 'left', type: 'mouse', x: 640, y: 400 }],
            ]);
        });

        it('releases a button let go over the letterbox bars or outside the canvas', () => {
            render(<FlowBrowser active />);
            vi.spyOn(canvas(), 'getBoundingClientRect').mockReturnValue({
                height: 400,
                left: 0,
                top: 0,
                width: 800,
            } as DOMRect);
            const capture = vi.spyOn(canvas(), 'setPointerCapture');
            fireEvent.pointerDown(canvas(), { button: 0, clientX: 400, clientY: 200, pointerId: 7 });
            fireEvent.pointerMove(canvas(), { buttons: 1, clientX: 20, clientY: 200 });
            fireEvent.pointerUp(canvas(), { button: 0, clientX: 20, clientY: 900 });

            expect(capture).toHaveBeenCalledWith(7);
            expect(socket.send.mock.calls).toEqual([
                [{ action: 'down', button: 'left', type: 'mouse', x: 640, y: 400 }],
                [{ action: 'move', button: 'left', type: 'mouse', x: 0, y: 400 }],
                [{ action: 'up', button: 'left', type: 'mouse', x: 0, y: 800 }],
            ]);
        });

        it('ignores a press or a free move on the letterbox bars', () => {
            render(<FlowBrowser active />);
            vi.spyOn(canvas(), 'getBoundingClientRect').mockReturnValue({
                height: 400,
                left: 0,
                top: 0,
                width: 800,
            } as DOMRect);
            fireEvent.pointerDown(canvas(), { button: 0, clientX: 20, clientY: 200 });
            fireEvent.pointerMove(canvas(), { buttons: 0, clientX: 20, clientY: 200 });

            expect(socket.send).not.toHaveBeenCalled();
        });

        it('names the middle and right buttons', () => {
            render(<FlowBrowser active />);
            placeCanvas();
            fireEvent.pointerDown(canvas(), { button: 1, clientX: 0, clientY: 0 });
            fireEvent.pointerDown(canvas(), { button: 2, clientX: 0, clientY: 0 });

            expect(socket.send.mock.calls).toEqual([
                [{ action: 'down', button: 'middle', type: 'mouse', x: 0, y: 0 }],
                [{ action: 'down', button: 'right', type: 'mouse', x: 0, y: 0 }],
            ]);
        });

        it('keeps touch gestures from scrolling the page', () => {
            render(<FlowBrowser active />);

            expect(canvas().style.touchAction).toBe('none');
        });

        it('releases a held button when the gesture is cancelled', () => {
            render(<FlowBrowser active />);
            placeCanvas();
            fireEvent.pointerDown(canvas(), { button: 0, clientX: 320, clientY: 200 });
            fireEvent.pointerCancel(canvas(), { clientX: 0, clientY: 0 });
            fireEvent.pointerCancel(canvas(), { clientX: 0, clientY: 0 });

            expect(socket.send.mock.calls).toEqual([
                [{ action: 'down', button: 'left', type: 'mouse', x: 640, y: 400 }],
                [{ action: 'up', button: 'left', type: 'mouse', x: 640, y: 400 }],
            ]);
        });

        it('releases a held button when the canvas loses pointer capture', () => {
            render(<FlowBrowser active />);
            placeCanvas();
            fireEvent.pointerDown(canvas(), { button: 0, clientX: 320, clientY: 200 });
            fireEvent.pointerUp(canvas(), { button: 0, clientX: 320, clientY: 200 });
            fireEvent.lostPointerCapture(canvas());
            fireEvent.pointerDown(canvas(), { button: 2, clientX: 10, clientY: 20 });
            fireEvent.lostPointerCapture(canvas());

            expect(socket.send.mock.calls).toEqual([
                [{ action: 'down', button: 'left', type: 'mouse', x: 640, y: 400 }],
                [{ action: 'up', button: 'left', type: 'mouse', x: 640, y: 400 }],
                [{ action: 'down', button: 'right', type: 'mouse', x: 20, y: 40 }],
                [{ action: 'up', button: 'right', type: 'mouse', x: 20, y: 40 }],
            ]);
        });

        it('sends at most one pointer move per animation frame, the latest', () => {
            const frames: FrameRequestCallback[] = [];
            vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => frames.push(callback));
            vi.stubGlobal('cancelAnimationFrame', vi.fn());
            render(<FlowBrowser active />);
            placeCanvas();
            fireEvent.pointerMove(canvas(), { buttons: 0, clientX: 10, clientY: 20 });
            fireEvent.pointerMove(canvas(), { buttons: 0, clientX: 30, clientY: 40 });

            expect(socket.send).not.toHaveBeenCalled();
            expect(frames).toHaveLength(1);

            frames[0]!(0);
            fireEvent.pointerMove(canvas(), { buttons: 0, clientX: 50, clientY: 60 });
            fireEvent.pointerDown(canvas(), { button: 0, clientX: 50, clientY: 60 });

            expect(socket.send.mock.calls).toEqual([
                [{ action: 'move', button: '', type: 'mouse', x: 60, y: 80 }],
                [{ action: 'move', button: '', type: 'mouse', x: 100, y: 120 }],
                [{ action: 'down', button: 'left', type: 'mouse', x: 100, y: 120 }],
            ]);

            frames[1]!(0);

            expect(socket.send).toHaveBeenCalledTimes(3);
        });

        it('forwards a pointer move with the pressed button', () => {
            const frames: FrameRequestCallback[] = [];
            vi.stubGlobal('requestAnimationFrame', (callback: FrameRequestCallback) => frames.push(callback));
            render(<FlowBrowser active />);
            placeCanvas();
            fireEvent.pointerMove(canvas(), { buttons: 0, clientX: 10, clientY: 20 });
            frames[0]!(0);
            fireEvent.pointerMove(canvas(), { buttons: 2, clientX: 10, clientY: 20 });
            frames[1]!(0);

            expect(socket.send.mock.calls).toEqual([
                [{ action: 'move', button: '', type: 'mouse', x: 20, y: 40 }],
                [{ action: 'move', button: 'right', type: 'mouse', x: 20, y: 40 }],
            ]);
        });

        it('forwards a wheel scroll and keeps it from the page', () => {
            render(<FlowBrowser active />);
            placeCanvas();
            const scrolled = fireEvent.wheel(canvas(), { clientX: 320, clientY: 200, deltaX: 0, deltaY: 120 });

            expect(scrolled).toBe(false);
            expect(socket.send).toHaveBeenCalledWith({ deltaX: 0, deltaY: 120, type: 'wheel', x: 640, y: 400 });
        });

        it('forwards printable input as text', () => {
            render(<FlowBrowser active />);
            const typed = fireEvent.keyDown(canvas(), { code: 'KeyA', key: 'a' });
            fireEvent.keyUp(canvas(), { code: 'KeyA', key: 'a' });

            expect(typed).toBe(false);
            expect(socket.send.mock.calls).toEqual([[{ text: 'a', type: 'text' }]]);
        });

        it('forwards characters typed with AltGr as text', () => {
            render(<FlowBrowser active />);
            fireEvent.keyDown(canvas(), { altKey: true, code: 'KeyQ', ctrlKey: true, key: '@' });
            fireEvent.keyDown(canvas(), { code: 'KeyE', ctrlKey: true, key: '€', modifierAltGraph: true });

            expect(socket.send.mock.calls).toEqual([[{ text: '@', type: 'text' }], [{ text: '€', type: 'text' }]]);
        });

        it('forwards other keys with their modifier bits', () => {
            render(<FlowBrowser active />);
            const pressed = fireEvent.keyDown(canvas(), { code: 'Enter', key: 'Enter', shiftKey: true });
            fireEvent.keyUp(canvas(), { code: 'Enter', key: 'Enter' });
            fireEvent.keyDown(canvas(), { altKey: true, code: 'KeyA', ctrlKey: true, key: 'a', metaKey: true });

            expect(pressed).toBe(false);
            expect(socket.send.mock.calls).toEqual([
                [{ action: 'down', code: 'Enter', key: 'Enter', modifiers: 8, type: 'key' }],
                [{ action: 'up', code: 'Enter', key: 'Enter', modifiers: 0, type: 'key' }],
                [{ action: 'down', code: 'KeyA', key: 'a', modifiers: 7, type: 'key' }],
            ]);
        });

        it('navigates to the address typed into the bar', async () => {
            render(<FlowBrowser active />);
            const address = screen.getByRole('textbox', { name: 'Address' });
            await userEvent.clear(address);
            await userEvent.type(address, 'https://target.example/admin{Enter}');

            expect(socket.send).toHaveBeenCalledWith({ type: 'navigate', url: 'https://target.example/admin' });
        });

        it('replaces a typed address once the page moves', async () => {
            const { rerender } = render(<FlowBrowser active />);
            await userEvent.type(screen.getByRole('textbox', { name: 'Address' }), '/half-typed');
            socket.state = session({
                controllerId: 3,
                humanControl: true,
                url: 'https://target.example/home',
                you: true,
            });
            rerender(<FlowBrowser active />);

            expect(screen.getByRole('textbox', { name: 'Address' })).toHaveValue('https://target.example/home');
        });
    });

    describe('someone else in control', () => {
        beforeEach(() => {
            socket.state = session({ controllerId: 9, humanControl: true });
        });

        it('offers no takeover to a viewer who is not a flow admin', () => {
            render(<FlowBrowser active />);

            expect(screen.getByText('Another user is driving')).toBeInTheDocument();
            expect(screen.queryByRole('button', { name: 'Take control' })).not.toBeInTheDocument();
        });

        it('lets a flow admin take over', async () => {
            viewer.privileges = ['flows.admin'];

            render(<FlowBrowser active />);
            await userEvent.click(screen.getByRole('button', { name: 'Take control' }));

            expect(socket.send).toHaveBeenCalledWith({ type: 'take' });
        });
    });
});
