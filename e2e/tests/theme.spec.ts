import { expect, test } from '@playwright/test';
import { LENA, mockApi } from './api';

// Themes (family-hub design 2026-11-28): the family look from family-hub-theme, with the person's theme from the hub
test('the page loads theme-init.js', async ({ request }) => {
    const response = await request.get('/theme-init.js');
    expect(response.status()).toBe(200);
    expect(response.headers()['content-type']).toContain('javascript');
    expect(await response.text()).toContain('family-theme');
});

test('the person theme is applied after login', async ({ page }) => {
    const unknown = await mockApi(page);
    await page.goto('/theme-init.js');
    await page.evaluate(() => localStorage.removeItem('family-theme'));
    await page.goto('/');
    await expect(page.getByText('Muster Elektro AG').first()).toBeVisible();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'aurora');
    // Applied from who is logged in (written to storage), not only from the last page load
    await expect.poll(() => page.evaluate(() => localStorage.getItem('family-theme'))).toBe('aurora');
    expect(unknown).toEqual([]);
});

test('the cards are the family look: glass', async ({ page }) => {
    const unknown = await mockApi(page);
    await page.goto('/');
    await expect(page.getByText('Muster Elektro AG').first()).toBeVisible();
    // Asked again until it holds: a card being replaced while the page loads has no style
    await expect.poll(() => page.locator('.glass-card').first().evaluate((e) => getComputedStyle(e).backdropFilter)).toContain('blur');
    expect(unknown).toEqual([]);
});

// On a white card a 1px border changing colour is hard to see: a focused field also gets a ring (light themes design)
test('a focused field shows a ring in the light themes', async ({ page }) => {
    await mockApi(page, { 'GET /api/me': (route) => route.fulfill({ json: { ...LENA, theme: 'light' } }) });
    await page.goto('/einstellungen');
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'light');
    const field = page.locator('input[type=text], input[type=email], input:not([type]), textarea').first();
    await field.focus();
    await expect.poll(() => field.evaluate((e) => getComputedStyle(e).boxShadow)).toMatch(/rgb.*\dpx/);
});

// A short hub outage must not reset a person's look to the default (only a logout or no access does)
test('a hub outage keeps the theme', async ({ page }) => {
    let down = false;
    await mockApi(page, { 'GET /api/me': (route) => down
        ? route.fulfill({ status: 503, json: { detail: 'hub_unavailable' } })
        : route.fulfill({ json: { ...LENA, theme: 'pastel' } }) });
    await page.goto('/');
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'pastel');
    down = true;
    await page.reload();
    await expect(page.getByRole('button', { name: /Nochmals versuchen|Try again/ })).toBeVisible();
    await expect(page.locator('html')).toHaveAttribute('data-theme', 'pastel');
});

// theme-init.js has no hash in its name: a long-cached copy would keep an old list of themes, so a new theme would
// start as the default on every load until the cache expired
test('nginx never lets the browser keep theme-init.js', async () => {
    const fs = await import('node:fs');
    const path = await import('node:path');
    const conf = fs.readFileSync(path.resolve(__dirname, '../../frontend/nginx.conf'), 'utf8');
    expect(conf.match(/location = \/theme-init\.js \{([^}]*)\}/)?.[1] ?? '').toMatch(/add_header Cache-Control "no-cache"/);
});
