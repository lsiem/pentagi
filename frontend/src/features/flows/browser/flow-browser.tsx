import type { KeyboardEvent, PointerEvent } from 'react';

import { ArrowLeft, Globe, RotateCw } from 'lucide-react';
import { useEffect, useRef, useState } from 'react';

import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Empty, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty';
import { Input } from '@/components/ui/input';
import { useFlow } from '@/providers/flow-provider';
import { useUser } from '@/providers/user-provider';

import { toViewport, VIEWPORT } from './browser-coordinates';
import { useBrowserSocket } from './use-browser-socket';

interface FlowBrowserProps {
    active: boolean;
}

const MOUSE_BUTTONS = ['left', 'middle', 'right'] as const;

// PointerEvent.buttons is a bitmask in another order than PointerEvent.button.
const pressedButton = (buttons: number) => {
    if (buttons & 1) {
        return 'left';
    }

    if (buttons & 2) {
        return 'right';
    }

    if (buttons & 4) {
        return 'middle';
    }

    return '';
};

// Chromium's Input.dispatchKeyEvent modifier bits.
const modifierBits = (event: KeyboardEvent) =>
    (event.altKey ? 1 : 0) | (event.ctrlKey ? 2 : 0) | (event.metaKey ? 4 : 0) | (event.shiftKey ? 8 : 0);

// Windows reports AltGr as Ctrl+Alt, so a character typed with it arrives with ctrlKey set.
const isPrintable = (event: KeyboardEvent) =>
    [...event.key].length === 1 &&
    !event.metaKey &&
    (!event.ctrlKey || event.altKey || event.getModifierState('AltGraph'));

type Point = { x: number; y: number };

function FlowBrowser({ active }: FlowBrowserProps) {
    const { flowId } = useFlow();
    const { authInfo } = useUser();
    const { connected, error, onFrame, send, state } = useBrowserSocket(flowId, active);
    const canvasRef = useRef<HTMLCanvasElement>(null);
    const [draft, setDraft] = useState<null | { typed: string; url: string }>(null);
    const [note, setNote] = useState('');
    const heldRef = useRef(new Set<string>());
    const pointRef = useRef<null | Point>(null);
    const moveRef = useRef<null | Record<string, unknown>>(null);
    const frameRef = useRef<null | number>(null);

    const privileges = authInfo?.privileges ?? [];
    const isAdmin = privileges.includes('flows.admin');
    const canTake = isAdmin || privileges.includes('flows.edit');
    const isOpen = state?.active === true;
    const you = isOpen && state.you;
    const pageUrl = state?.url ?? '';
    const address = draft?.url === pageUrl ? draft.typed : pageUrl;

    useEffect(() => {
        let latest = 0;

        // Decoding is asynchronous, so a frame that finishes after a newer one is dropped.
        return onFrame((jpeg) => {
            const sequence = ++latest;

            createImageBitmap(jpeg).then(
                (bitmap) => {
                    if (sequence === latest) {
                        canvasRef.current?.getContext('2d')?.drawImage(bitmap, 0, 0, VIEWPORT.width, VIEWPORT.height);
                    }

                    bitmap.close();
                },
                () => undefined,
            );
        });
    }, [onFrame]);

    // React registers wheel listeners as passive, so preventDefault only works on a native one.
    useEffect(() => {
        const canvas = canvasRef.current;

        if (!canvas || !you) {
            return;
        }

        const onWheel = (event: WheelEvent) => {
            event.preventDefault();

            const point = toViewport(event.clientX, event.clientY, canvas.getBoundingClientRect());

            if (point) {
                send({ deltaX: event.deltaX, deltaY: event.deltaY, type: 'wheel', ...point });
            }
        };

        canvas.addEventListener('wheel', onWheel, { passive: false });

        return () => canvas.removeEventListener('wheel', onWheel);
    }, [send, you]);

    useEffect(() => {
        const held = heldRef.current;

        return () => {
            if (frameRef.current !== null) {
                cancelAnimationFrame(frameRef.current);
                frameRef.current = null;
            }

            moveRef.current = null;
            held.clear();
        };
    }, [you]);

    if (state === null) {
        return (
            <Empty>
                <EmptyHeader>
                    <EmptyMedia variant="icon">
                        <Globe />
                    </EmptyMedia>
                    <EmptyTitle>{error ?? 'Connecting to the browser view'}</EmptyTitle>
                </EmptyHeader>
            </Empty>
        );
    }

    if (!isOpen) {
        return (
            <Empty>
                <EmptyHeader>
                    <EmptyMedia variant="icon">
                        <Globe />
                    </EmptyMedia>
                    <EmptyTitle>The agent has not opened a browser in this flow</EmptyTitle>
                    <EmptyDescription>The live page appears here once the agent opens one</EmptyDescription>
                </EmptyHeader>
            </Empty>
        );
    }

    // A button pressed on the image must be released in the remote browser even when let go over
    // the bars or past the canvas, or Chromium keeps it held and every later move becomes a drag.
    const pointAt = (event: PointerEvent<HTMLCanvasElement>, clamp: boolean) =>
        toViewport(event.clientX, event.clientY, event.currentTarget.getBoundingClientRect(), { clamp });

    const flushMove = () => {
        if (frameRef.current !== null) {
            cancelAnimationFrame(frameRef.current);
            frameRef.current = null;
        }

        const move = moveRef.current;
        moveRef.current = null;

        if (move) {
            send(move);
        }
    };

    const onPointerButton = (action: 'down' | 'up', event: PointerEvent<HTMLCanvasElement>) => {
        const button = MOUSE_BUTTONS[event.button];
        const point = pointAt(event, action === 'up');

        if (!you || !button || !point) {
            return;
        }

        event.preventDefault();
        flushMove();
        pointRef.current = point;

        if (action === 'down') {
            event.currentTarget.focus();
            event.currentTarget.setPointerCapture(event.pointerId);
            heldRef.current.add(button);
        } else {
            heldRef.current.delete(button);
        }

        send({ action, button, type: 'mouse', ...point });
    };

    // A cancelled gesture sends no pointerup, so whatever is still held is released where the
    // pointer was last seen.
    const releaseHeld = () => {
        flushMove();

        const point = pointRef.current;

        if (!you || !point) {
            return;
        }

        for (const button of heldRef.current) {
            send({ action: 'up', button, type: 'mouse', ...point });
        }

        heldRef.current.clear();
    };

    const onPointerMove = (event: PointerEvent<HTMLCanvasElement>) => {
        const button = pressedButton(event.buttons);
        const point = pointAt(event, button !== '');

        if (!you || !point) {
            return;
        }

        pointRef.current = point;
        moveRef.current = { action: 'move', button, type: 'mouse', ...point };
        frameRef.current ??= requestAnimationFrame(() => {
            frameRef.current = null;
            flushMove();
        });
    };

    const onKey = (action: 'down' | 'up') => (event: KeyboardEvent<HTMLCanvasElement>) => {
        if (!you) {
            return;
        }

        event.preventDefault();

        if (isPrintable(event)) {
            if (action === 'down') {
                send({ text: event.key, type: 'text' });
            }

            return;
        }

        send({ action, code: event.code, key: event.key, modifiers: modifierBits(event), type: 'key' });
    };

    const showTake = !you && (state.humanControl ? isAdmin : canTake);

    return (
        <div className="flex h-full flex-col gap-2">
            {state.helpReason && (
                <Alert>
                    <AlertTitle>Agent needs help</AlertTitle>
                    <AlertDescription>{state.helpReason}</AlertDescription>
                </Alert>
            )}

            <div className="flex items-center gap-2">
                <span className="text-muted-foreground text-sm whitespace-nowrap">
                    {you ? 'You are driving' : state.humanControl ? 'Another user is driving' : 'The agent is driving'}
                </span>
                {showTake && (
                    <Button
                        onClick={() => send({ type: 'take' })}
                        size="sm"
                    >
                        Take control
                    </Button>
                )}
                {you && (
                    <>
                        <Input
                            aria-label="Note for the agent"
                            className="h-8"
                            onChange={(event) => setNote(event.target.value)}
                            placeholder="Note for the agent"
                            value={note}
                        />
                        <Button
                            onClick={() => {
                                send({ note, type: 'release' });
                                setNote('');
                            }}
                            size="sm"
                        >
                            Hand back to agent
                        </Button>
                    </>
                )}
            </div>

            <form
                className="flex items-center gap-1"
                onSubmit={(event) => {
                    event.preventDefault();

                    if (you && address) {
                        send({ type: 'navigate', url: address });
                    }
                }}
            >
                {you && (
                    <>
                        <Button
                            aria-label="Back"
                            onClick={() => send({ type: 'back' })}
                            size="icon-sm"
                            type="button"
                            variant="ghost"
                        >
                            <ArrowLeft />
                        </Button>
                        <Button
                            aria-label="Reload"
                            onClick={() => send({ type: 'reload' })}
                            size="icon-sm"
                            type="button"
                            variant="ghost"
                        >
                            <RotateCw />
                        </Button>
                    </>
                )}
                <Input
                    aria-label="Address"
                    className="h-8"
                    onChange={(event) => setDraft({ typed: event.target.value, url: pageUrl })}
                    readOnly={!you}
                    title={state.title}
                    value={address}
                />
            </form>

            {!connected && <p className="text-muted-foreground text-sm">Connection lost, reconnecting</p>}
            {error && <p className="text-destructive text-sm">{error}</p>}

            <canvas
                className="focus-visible:ring-ring min-h-0 w-full flex-1 bg-black object-contain outline-none focus-visible:ring-1"
                height={VIEWPORT.height}
                onContextMenu={(event) => you && event.preventDefault()}
                onKeyDown={onKey('down')}
                onKeyUp={onKey('up')}
                onLostPointerCapture={releaseHeld}
                onPointerCancel={releaseHeld}
                onPointerDown={(event) => onPointerButton('down', event)}
                onPointerMove={onPointerMove}
                onPointerUp={(event) => onPointerButton('up', event)}
                ref={canvasRef}
                style={you ? { touchAction: 'none' } : undefined}
                tabIndex={you ? 0 : undefined}
                width={VIEWPORT.width}
            />
        </div>
    );
}

export default FlowBrowser;
