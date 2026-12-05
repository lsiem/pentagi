import { describe, expect, it } from 'vitest';

import type { BrowserWsTransport } from './ws-browser.ts';

import { MockWorld } from './world.ts';
import { handleBrowserConnection } from './ws-browser.ts';

const PATH = '/api/v1/flows/5/browser/ws';

const recordingTransport = () => {
    const sent: Array<Buffer | string> = [];
    const closed: Array<{ code?: number; reason?: string }> = [];
    const transport: BrowserWsTransport = {
        close: (options = {}) => closed.push(options),
        send: (data) => sent.push(data),
    };

    return { closed, sent, transport };
};

describe('browser socket mock', () => {
    it('sends the opening messages in order, objects as JSON text and buffers as binary', () => {
        const frame = Buffer.from([0xff, 0xd8, 0xff, 0xd9]);
        const world = new MockWorld({
            browserSockets: { [PATH]: { onOpen: [{ active: true, type: 'state' }, frame] } },
        });
        const { sent, transport } = recordingTransport();

        handleBrowserConnection(world, PATH, transport);

        expect(sent).toEqual(['{"active":true,"type":"state"}', frame]);
    });

    it('answers a client message by its type and records every message received', () => {
        const world = new MockWorld({
            browserSockets: { [PATH]: { onOpen: [], replies: { take: [{ type: 'state', you: true }] } } },
        });
        const { sent, transport } = recordingTransport();
        const connection = handleBrowserConnection(world, PATH, transport);

        connection.onMessage('{"type":"take"}');
        connection.onMessage('{"note":"","type":"release"}');

        expect(sent).toEqual(['{"type":"state","you":true}']);
        expect(world.browserSocketMessages).toEqual([{ type: 'take' }, { note: '', type: 'release' }]);
    });

    it('reports a socket without a cassette entry as unmatched and closes it', () => {
        const world = new MockWorld({});
        const { closed, sent, transport } = recordingTransport();

        handleBrowserConnection(world, PATH, transport);

        expect(world.unmatched).toEqual([`ws ${PATH}`]);
        expect(closed).toEqual([{ code: 1011, reason: `e2e: no cassette entry for ws ${PATH}` }]);
        expect(sent).toEqual([]);
    });
});
