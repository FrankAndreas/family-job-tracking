import AxeBuilder from '@axe-core/playwright';
import { expect, test } from '@playwright/test';
import type { CalendarLink } from '../../frontend/src/types';
import { mockApi } from './api';

test('the calendar link is made, replaced and taken away', async ({ page }) => {
    const sent: string[] = [];
    let link: CalendarLink = { path: null, outside: false };
    const answer = (path: string | null) => async (route: import('@playwright/test').Route) => {
        sent.push(route.request().method());
        link = { ...link, path };
        await route.fulfill({ json: link });
    };
    let made = 0;
    await mockApi(page, {
        'GET /api/me/calendar': (route) => route.fulfill({ json: link }),
        'POST /api/me/calendar': (route) => answer(`/api/calendar/secret${++made}.ics`)(route),
        'DELETE /api/me/calendar': (route) => answer(null)(route),
    });
    const questions: string[] = [];
    page.on('dialog', (dialog) => {
        questions.push(dialog.message());
        void dialog.accept();
    });
    await page.goto('/einstellungen');
    const card = page.locator('section', { has: page.getByRole('heading', { name: 'Termine im Kalender' }) });
    const address = card.getByLabel('Dein Kalender-Link');
    const atHome = card.getByText('Dieser Link geht nur zu Hause');
    await expect(address).toHaveCount(0);

    await card.getByRole('button', { name: 'Link erstellen' }).click();
    await expect(address).toHaveValue('http://localhost:3120/api/calendar/secret1.ics');
    await expect(card.getByRole('link', { name: 'Auf diesem Gerät abonnieren' })).toHaveAttribute('href', 'webcal://localhost:3120/api/calendar/secret1.ics');
    await expect(atHome).toBeVisible();
    const { violations } = await new AxeBuilder({ page }).analyze();
    expect(violations.map((v) => v.id)).toEqual([]);
    expect(questions).toEqual([]);

    await card.getByRole('button', { name: 'Neuer Link' }).click();
    await expect(address).toHaveValue(/secret2/);
    await card.getByRole('button', { name: 'Ausschalten' }).click();
    await expect(address).toHaveCount(0);
    expect(questions).toHaveLength(2);
    expect(sent).toEqual(['POST', 'POST', 'DELETE']);

    // From outside the link works everywhere
    link = { path: '/api/calendar/secret3.ics', outside: true };
    await page.reload();
    await expect(address).toHaveValue(/secret3/);
    await expect(atHome).toHaveCount(0);
});
