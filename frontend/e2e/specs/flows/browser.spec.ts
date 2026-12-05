import { expect, test } from '../../fixtures/test.ts';
import { expectCleanPage } from '../../helpers/errors.ts';
import { BROWSER_HELP_REASON, browserCassette } from '../../mocks/cassettes/flows.ts';

test.describe('flow browser tab', { tag: '@flows' }, () => {
    test.describe('with the browser service enabled', () => {
        test.use({ cassette: browserCassette() });

        test('shows the help request, takes control and hands it back', async ({ page, pageErrorLog, world }) => {
            await page.goto('/flows');
            await page.getByRole('row', { name: /E2E Alpha/ }).click();
            await page.getByRole('tab', { name: 'Browser' }).click();

            const panel = page.getByRole('tabpanel', { name: 'Browser' });

            await expect(panel.getByText('Agent needs help')).toBeVisible();
            await expect(panel.getByText(BROWSER_HELP_REASON)).toBeVisible();
            await expect(panel.getByText('The agent is driving')).toBeVisible();

            await panel.getByRole('button', { name: 'Take control' }).click();
            await expect(panel.getByText('You are driving')).toBeVisible();

            await panel.getByRole('textbox', { name: 'Note for the agent' }).fill('solved the CAPTCHA');
            await panel.getByRole('button', { name: 'Hand back to agent' }).click();
            await expect
                .poll(() => world.browserSocketMessages)
                .toEqual([{ type: 'take' }, { note: 'solved the CAPTCHA', type: 'release' }]);
            expectCleanPage(pageErrorLog);
        });
    });

    test.describe('with the browser service disabled', () => {
        test.use({ cassette: browserCassette({ browserEnabled: false }) });

        test('offers no Browser tab', async ({ page, pageErrorLog }) => {
            await page.goto('/flows');
            await page.getByRole('row', { name: /E2E Alpha/ }).click();

            await expect(page.getByRole('tab', { name: 'Screenshots' })).toBeVisible();
            await expect(page.getByRole('tab', { name: 'Browser' })).toHaveCount(0);
            expectCleanPage(pageErrorLog);
        });
    });
});
