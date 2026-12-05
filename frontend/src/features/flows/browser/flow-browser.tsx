import type { ClipboardEvent, CompositionEvent, FormEvent, KeyboardEvent, PointerEvent } from 'react';

import { ArrowLeft, Globe, RotateCw } from 'lucide-react';
import { useCallback, useEffect, useId, useRef, useState } from 'react';

import { Alert, AlertDescription, AlertTitle } from '@/components/ui/alert';
import { Button } from '@/components/ui/button';
import { Empty, EmptyContent, EmptyDescription, EmptyHeader, EmptyMedia, EmptyTitle } from '@/components/ui/empty';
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

// A second Escape within this many milliseconds leaves the page instead of reaching it: every
// other key, Tab included, belongs to the remote page, so this is the way out for a keyboard user.
const ESCAPE_CHORD_MS = 500;

// Keys the input leaves to the platform: a dead key or an IME composes a character, and Ctrl+V
// or Cmd+V raises the paste event that carries the clipboard.
const isLeftToInput = (event: KeyboardEvent) =>
    event.nativeEvent.isComposing ||
    event.key === 'Process' ||
    event.key === 'Dead' ||
    ((event.ctrlKey || event.metaKey) && !event.altKey && event.code === 'KeyV');

const drawFrame = (canvas: HTMLCanvasElement | null, frame: ImageBitmap | null) => {
    if (canvas && frame) {
        canvas.getContext('2d')?.drawImage(frame, 0, 0, VIEWPORT.width, VIEWPORT.height);
    }
};

type Point = { x: number; y: number };

function FlowBrowser({ active }: FlowBrowserProps) {
    const { flowId } = useFlow();
    const { authInfo } = useUser();
    const { connected, error, onFrame, retry, send, state, stopped } = useBrowserSocket(flowId, active);
    const canvasRef = useRef<HTMLCanvasElement | null>(null);
    const keyboardRef = useRef<HTMLTextAreaElement>(null);
    const lastFrameRef = useRef<ImageBitmap | null>(null);
    const composingRef = useRef(false);
    const escapeAtRef = useRef<null | number>(null);
    const hintId = useId();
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

        // Decoding is asynchronous, so a frame that finishes after a newer one is dropped. The
        // latest is kept for a canvas that mounts later: the server sends a static page only once.
        const unsubscribe = onFrame((jpeg) => {
            const sequence = ++latest;

            createImageBitmap(jpeg).then(
                (bitmap) => {
                    if (sequence !== latest) {
                        bitmap.close();

                        return;
                    }

                    lastFrameRef.current?.close();
                    lastFrameRef.current = bitmap;
                    drawFrame(canvasRef.current, bitmap);
                },
                () => undefined,
            );
        });

        return () => {
            unsubscribe();
            lastFrameRef.current?.close();
            lastFrameRef.current = null;
        };
    }, [onFrame]);

    const attachCanvas = useCallback((canvas: HTMLCanvasElement | null) => {
        canvasRef.current = canvas;
        drawFrame(canvas, lastFrameRef.current);
    }, []);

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
                {stopped && (
                    <EmptyContent>
                        <Button
                            onClick={retry}
                            size="sm"
                        >
                            Retry
                        </Button>
                    </EmptyContent>
                )}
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
            keyboardRef.current?.focus();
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

    const onKey = (action: 'down' | 'up', event: KeyboardEvent<HTMLTextAreaElement>) => {
        if (!you || isLeftToInput(event)) {
            return;
        }

        event.preventDefault();

        if (action === 'down' && event.key === 'Escape') {
            const previous = escapeAtRef.current;
            escapeAtRef.current = event.timeStamp;

            if (previous !== null && event.timeStamp - previous < ESCAPE_CHORD_MS) {
                escapeAtRef.current = null;
                event.currentTarget.blur();

                return;
            }
        } else if (action === 'down') {
            escapeAtRef.current = null;
        }

        const { code, key } = event;

        // A printable key carries its character, so the page gets the key events and the input
        // together; Ctrl and Alt are dropped because AltGr reports them for the character it types.
        if (isPrintable(event)) {
            const modifiers = event.shiftKey ? 8 : 0;
            send(
                action === 'down'
                    ? { action, code, key, modifiers, text: key, type: 'key' }
                    : { action, code, key, modifiers, type: 'key' },
            );

            return;
        }

        send({ action, code, key, modifiers: modifierBits(event), type: 'key' });
    };

    const sendText = (text: string) => {
        if (you && text) {
            send({ text, type: 'text' });
        }
    };

    const onPaste = (event: ClipboardEvent<HTMLTextAreaElement>) => {
        event.preventDefault();
        sendText(event.clipboardData.getData('text/plain'));
    };

    const onInput = (event: FormEvent<HTMLTextAreaElement>) => {
        if (composingRef.current) {
            return;
        }

        sendText(event.currentTarget.value);
        event.currentTarget.value = '';
    };

    const onCompositionEnd = (event: CompositionEvent<HTMLTextAreaElement>) => {
        composingRef.current = false;
        sendText(event.data);
        event.currentTarget.value = '';
    };

    const showTake = !you && (state.humanControl ? isAdmin : canTake);
    const driver = you
        ? 'You are driving. The agent is paused until you hand control back.'
        : state.humanControl
          ? `${state.controller || 'Another user'} is driving. The agent is paused.`
          : 'The agent is driving';
    const takeButton = (
        <Button
            onClick={() => send({ type: 'take' })}
            size="sm"
        >
            Take control
        </Button>
    );

    return (
        <div className="flex h-full flex-col gap-2">
            {state.helpReason && (
                <Alert>
                    <AlertTitle>Agent needs help</AlertTitle>
                    <AlertDescription>
                        <p>{state.helpReason}</p>
                        {showTake && takeButton}
                    </AlertDescription>
                </Alert>
            )}

            <div className="flex items-center gap-2">
                <span
                    aria-live="polite"
                    className="text-muted-foreground text-sm whitespace-nowrap"
                    role="status"
                >
                    {driver}
                </span>
                {showTake && !state.helpReason && takeButton}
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

            {!connected ? (
                <p className="text-muted-foreground text-sm">
                    {stopped ? error : 'Connection lost, reconnecting'}
                    {stopped && (
                        <Button
                            className="ml-2"
                            onClick={retry}
                            size="sm"
                            variant="outline"
                        >
                            Retry
                        </Button>
                    )}
                </p>
            ) : (
                error && <p className="text-destructive text-sm">{error}</p>
            )}

            <div className="focus-within:ring-ring relative flex min-h-0 flex-1 focus-within:ring-1">
                <canvas
                    aria-label="Live view of the browser page"
                    className="min-h-0 w-full flex-1 bg-black object-contain outline-none"
                    height={VIEWPORT.height}
                    onContextMenu={(event) => you && event.preventDefault()}
                    onLostPointerCapture={releaseHeld}
                    onPointerCancel={releaseHeld}
                    onPointerDown={(event) => onPointerButton('down', event)}
                    onPointerMove={onPointerMove}
                    onPointerUp={(event) => onPointerButton('up', event)}
                    ref={attachCanvas}
                    role="img"
                    style={you ? { touchAction: 'none' } : undefined}
                    width={VIEWPORT.width}
                />
                {you && (
                    <>
                        {/* An editable element is what a dead key, an IME and a paste need to work at all. */}
                        <textarea
                            aria-describedby={hintId}
                            aria-label="Keyboard input for the browser page"
                            autoCapitalize="off"
                            autoComplete="off"
                            className="pointer-events-none absolute top-0 left-0 size-px resize-none opacity-0"
                            onCompositionEnd={onCompositionEnd}
                            onCompositionStart={() => {
                                composingRef.current = true;
                            }}
                            onInput={onInput}
                            onKeyDown={(event) => onKey('down', event)}
                            onKeyUp={(event) => onKey('up', event)}
                            onPaste={onPaste}
                            ref={keyboardRef}
                            spellCheck={false}
                        />
                        <p
                            className="sr-only"
                            id={hintId}
                        >
                            Keys go to the page. Press Escape twice to move the focus out of it.
                        </p>
                    </>
                )}
            </div>
        </div>
    );
}

export default FlowBrowser;
