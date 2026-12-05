import { useCallback, useEffect, useRef, useState } from 'react';

import { baseUrl } from '@/models/api';

export interface BrowserState {
    active: boolean;
    controller: string;
    controllerId: null | number;
    helpReason: string;
    humanControl: boolean;
    title: string;
    url: string;
    you: boolean;
}

type FrameHandler = (jpeg: Blob) => void;

const RECONNECT_BASE_MS = 1_000;
const RECONNECT_MAX_MS = 15_000;
// A refused handshake (no access, feature off, flow gone) reaches the browser only as a close
// before open, so a socket that has never opened stops retrying after this many attempts. One
// that has opened retries for good: the server it reached is restarting, not refusing.
const MAX_UNOPENED_ATTEMPTS = 5;
const CONNECT_ERROR = 'Could not connect to the browser view';

const socketUrl = (flowId: string) => {
    const { host, protocol } = window.location;

    return `${protocol === 'https:' ? 'wss:' : 'ws:'}//${host}${baseUrl}/flows/${flowId}/browser/ws`;
};

const toState = (message: Record<string, unknown>): BrowserState => ({
    active: message.active === true,
    controller: typeof message.controller === 'string' ? message.controller : '',
    controllerId: typeof message.controllerId === 'number' ? message.controllerId : null,
    helpReason: typeof message.helpReason === 'string' ? message.helpReason : '',
    humanControl: message.humanControl === true,
    title: typeof message.title === 'string' ? message.title : '',
    url: typeof message.url === 'string' ? message.url : '',
    you: message.you === true,
});

export function useBrowserSocket(flowId: null | string, enabled: boolean) {
    const [connected, setConnected] = useState(false);
    const [error, setError] = useState<null | string>(null);
    const [state, setState] = useState<BrowserState | null>(null);
    const [stopped, setStopped] = useState(false);
    const [generation, setGeneration] = useState(0);
    const socketRef = useRef<null | WebSocket>(null);
    const handlersRef = useRef(new Set<FrameHandler>());

    useEffect(() => {
        if (!enabled || !flowId) {
            return;
        }

        let disposed = false;
        let attempt = 0;
        let unopened = 0;
        let everOpened = false;
        let timer: ReturnType<typeof setTimeout> | undefined;

        const connect = () => {
            const socket = new WebSocket(socketUrl(flowId));
            socket.binaryType = 'blob';
            socketRef.current = socket;
            let opened = false;

            socket.onopen = () => {
                opened = true;
                everOpened = true;
                attempt = 0;
                unopened = 0;
                setConnected(true);
                setError(null);
            };

            socket.onmessage = (event: MessageEvent) => {
                if (typeof event.data !== 'string') {
                    for (const handler of handlersRef.current) {
                        handler(event.data as Blob);
                    }

                    return;
                }

                let message: Record<string, unknown>;

                try {
                    message = JSON.parse(event.data) as Record<string, unknown>;
                } catch {
                    return;
                }

                if (message.type === 'state') {
                    setState(toState(message));
                    setError(null);
                } else if (message.type === 'error' && typeof message.message === 'string') {
                    setError(message.message);
                }
            };

            socket.onclose = () => {
                if (disposed) {
                    return;
                }

                setConnected(false);

                if (!opened) {
                    unopened += 1;
                    setError(CONNECT_ERROR);

                    if (!everOpened && unopened >= MAX_UNOPENED_ATTEMPTS) {
                        setState(null);
                        setStopped(true);

                        return;
                    }
                }

                timer = setTimeout(connect, Math.min(RECONNECT_BASE_MS * 2 ** attempt, RECONNECT_MAX_MS));
                attempt += 1;
            };
        };

        connect();

        return () => {
            disposed = true;
            clearTimeout(timer);
            socketRef.current?.close();
            socketRef.current = null;
            setConnected(false);
            setState(null);
            setError(null);
            setStopped(false);
        };
    }, [flowId, enabled, generation]);

    const retry = useCallback(() => setGeneration((value) => value + 1), []);

    const send = useCallback((message: Record<string, unknown>) => {
        const socket = socketRef.current;

        if (socket?.readyState === WebSocket.OPEN) {
            socket.send(JSON.stringify(message));
        }
    }, []);

    const onFrame = useCallback((handler: FrameHandler) => {
        handlersRef.current.add(handler);

        return () => {
            handlersRef.current.delete(handler);
        };
    }, []);

    return { connected, error, onFrame, retry, send, state, stopped };
}
