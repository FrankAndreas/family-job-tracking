import { expect, test } from '@playwright/test';
import { mockApi } from './api';

const MB = 1024 * 1024;
// Small files that say they are as large as their name does ("scan 26 MB.pdf"): real ones take the browser too long
const file = (name: string) => ({ name, mimeType: 'application/pdf', buffer: Buffer.from('%PDF') });
test.beforeEach(({ page }) =>
    page.addInitScript((mb) => {
        const size = Object.getOwnPropertyDescriptor(Blob.prototype, 'size')!.get!;
        Object.defineProperty(File.prototype, 'size', {
            get(this: File) {
                const named = / (\d+) MB/.exec(this.name);
                return named ? Number(named[1]) * mb : size.call(this);
            },
        });
    }, MB),
);

// Too large is said before anything is sent: a server that refuses an upload half way often just ends the connection
test('files that are too large are refused at once', async ({ page }) => {
    const sent: string[] = [];
    await mockApi(page, {
        'POST /api/applications/1/events': async (route) => {
            sent.push('event');
            await route.fulfill({ json: {} });
        },
        'POST /api/documents': async (route) => {
            sent.push('document');
            await route.fulfill({ json: {} });
        },
    });
    await page.goto('/bewerbungen/1');
    await page.getByRole('button', { name: '+ Ereignis' }).click();
    const files = page.locator('input[type=file]');
    const save = page.getByRole('button', { name: 'Speichern' });
    await files.setInputFiles([file('a 11 MB.pdf'), file('b 11 MB.pdf'), file('c 11 MB.pdf')]);
    await save.click();
    await expect(page.getByRole('alert')).toContainText('Die Dateien sind zusammen zu gross (33.0 MB, höchstens 29 MB auf einmal)');
    await files.setInputFiles([file('scan 26 MB.pdf')]);
    await save.click();
    await expect(page.getByRole('alert').filter({ hasText: 'scan 26 MB.pdf ist grösser als 25 MB' })).toBeVisible();
    expect(sent).toEqual([]);
    await files.setInputFiles([file('a 11 MB.pdf'), file('b 11 MB.pdf')]);
    await save.click();
    await expect.poll(() => sent).toEqual(['event']);

    await page.goto('/unterlagen');
    await page.getByLabel('Datei').setInputFiles(file('mappe 26 MB.pdf'));
    await page.getByRole('button', { name: 'Hochladen' }).click();
    await expect(page.getByRole('alert').filter({ hasText: 'mappe 26 MB.pdf ist grösser als 25 MB' })).toBeVisible();
    expect(sent).toEqual(['event']);
});

// From a proxy in between: its answer is a page, not the app's JSON
test('a proxy that refuses an upload is explained', async ({ page }) => {
    await mockApi(page, {
        'POST /api/applications/1/events': (route) => route.fulfill({ status: 413, contentType: 'text/html', body: '<h1>413</h1>' }),
    });
    await page.goto('/bewerbungen/1');
    await page.getByRole('button', { name: '+ Ereignis' }).click();
    await page.locator('input[type=file]').setInputFiles(file('a.pdf'));
    await page.getByRole('button', { name: 'Speichern' }).click();
    await expect(page.getByRole('alert')).toContainText('Das ist zu gross für einen Upload');
});
