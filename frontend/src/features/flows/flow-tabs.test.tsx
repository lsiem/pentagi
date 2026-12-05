import { render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

const page = vi.hoisted(() => ({ browserEnabled: true, helpReason: null as null | string }));

vi.mock('@/hooks/use-breakpoint', () => ({ useBreakpoint: () => ({ isDesktop: true }) }));
vi.mock('@/providers/flow-provider', () => ({
    useFlow: () => ({ flowData: { flow: { browser: { helpReason: page.helpReason } } } }),
}));
vi.mock('@/providers/system-settings-provider', () => ({
    useSystemSettings: () => ({ settings: { browserEnabled: page.browserEnabled } }),
}));

vi.mock('@/features/flows/agents/flow-agents', () => ({ default: () => null }));
vi.mock('@/features/flows/browser/flow-browser', () => ({
    default: ({ active }: { active: boolean }) => <div data-slot={active ? 'browser-active' : 'browser-idle'} />,
}));
vi.mock('@/features/flows/dashboard/flow-dashboard', () => ({ default: () => null }));
vi.mock('@/features/flows/files/flow-files', () => ({ default: () => null }));
vi.mock('@/features/flows/messages/flow-assistant-messages', () => ({ default: () => null }));
vi.mock('@/features/flows/messages/flow-automation-messages', () => ({ default: () => null }));
vi.mock('@/features/flows/screenshots/flow-screenshots', () => ({ default: () => null }));
vi.mock('@/features/flows/tasks/flow-tasks', () => ({ default: () => null }));
vi.mock('@/features/flows/terminal/flow-terminal', () => ({ default: () => null }));
vi.mock('@/features/flows/tools/flow-tools', () => ({ default: () => null }));
vi.mock('@/features/flows/vector-stores/flow-vector-stores', () => ({ default: () => null }));

import FlowTabs from './flow-tabs';

const renderTabs = (activeTab: string) =>
    render(
        <FlowTabs
            activeTab={activeTab}
            onTabChange={() => undefined}
        />,
    );

beforeEach(() => {
    page.browserEnabled = true;
    page.helpReason = null;
});

describe('FlowTabs', () => {
    it('offers no browser tab while the feature is off', () => {
        page.browserEnabled = false;

        renderTabs('browser');

        expect(screen.queryByRole('tab', { name: /Browser/ })).not.toBeInTheDocument();
        expect(screen.queryByTestId('browser-active')).not.toBeInTheDocument();
    });

    it('opens the browser view only on its own tab', () => {
        const { rerender } = renderTabs('browser');

        expect(screen.getByRole('tab', { name: 'Browser' })).toBeInTheDocument();
        expect(screen.getByTestId('browser-active')).toBeInTheDocument();

        rerender(
            <FlowTabs
                activeTab="terminal"
                onTabChange={() => undefined}
            />,
        );

        expect(screen.queryByTestId('browser-active')).not.toBeInTheDocument();
    });

    it('marks the browser tab while the agent waits for help', () => {
        page.helpReason = 'Solve the captcha';

        renderTabs('terminal');

        expect(screen.getByRole('tab', { name: 'Browser, needs help' })).toBeInTheDocument();
    });
});
