import type { BrowserContext } from '@playwright/test';

import type { BrowserSocketMessage } from './cassette.ts';
import type { MockWorld } from './world.ts';

export interface BrowserWsTransport {
    close: (options?: { code?: number; reason?: string }) => unknown;
    send: (data: Buffer | string) => void;
}

const BROWSER_WS_GLOB = '**/api/v1/flows/*/browser/ws';

const encode = (message: BrowserSocketMessage): Buffer | string =>
    Buffer.isBuffer(message) ? message : JSON.stringify(message);

export const handleBrowserConnection = (
    world: MockWorld,
    pathname: string,
    transport: BrowserWsTransport,
): { onMessage: (raw: string) => void } => {
    const script = world.matchBrowserSocket(pathname);

    if (!script) {
        world.reportUnmatched(`ws ${pathname}`);
        transport.close({ code: 1011, reason: `e2e: no cassette entry for ws ${pathname}` });

        return { onMessage: () => undefined };
    }

    script.onOpen.forEach((message) => transport.send(encode(message)));

    return {
        onMessage: (raw) => {
            const message = JSON.parse(raw) as Record<string, unknown>;

            world.recordBrowserSocketMessage(message);
            script.replies?.[String(message.type)]?.forEach((reply) => transport.send(encode(reply)));
        },
    };
};

export const installBrowserWsMock = async (context: BrowserContext, world: MockWorld): Promise<void> => {
    await context.routeWebSocket(BROWSER_WS_GLOB, (ws) => {
        const connection = handleBrowserConnection(world, new URL(ws.url()).pathname, ws);

        ws.onMessage((raw) => connection.onMessage(String(raw)));
    });
};
