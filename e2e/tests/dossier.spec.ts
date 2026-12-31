import { expect, test } from '@playwright/test';
import { mockApi } from './api';

// The dossier goes to companies: its name has the day it is here, also just after midnight, when it is yesterday in UTC
test.use({ timezoneId: 'Europe/Zurich' });
test('the dossier is named after the local day', async ({ page }) => {
    await page.clock.setFixedTime(new Date('2026-07-14T23:30:00Z')); // 01:30 on the 15th
    await mockApi(page, { 'GET /api/documents/dossier.pdf': (route) => route.fulfill({ contentType: 'application/pdf', body: '%PDF' }) });
    await page.goto('/unterlagen');
    const download = page.waitForEvent('download');
    await page.getByRole('button', { name: 'Dossier als PDF' }).click();
    expect((await download).suggestedFilename()).toBe('Bewerbungsdossier_2026-07-15.pdf');
});
