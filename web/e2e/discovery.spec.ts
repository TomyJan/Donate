import { expect, test } from '@playwright/test';

const origin = 'https://donate.tomys.top';

test('discovery resources are served as their own UTF-8 formats with only public page links', async ({
  request,
}) => {
  const robots = await request.get('/robots.txt');
  expect(robots.status()).toBe(200);
  expect(robots.headers()['content-type']).toContain('text/plain');
  const robotsText = await robots.text();
  expect(robotsText).toContain('User-agent: *\nAllow: /');
  expect(robotsText).toContain(`Sitemap: ${origin}/sitemap.xml`);
  expect(robotsText).not.toContain('Disallow:');

  const sitemap = await request.get('/sitemap.xml');
  expect(sitemap.status()).toBe(200);
  expect(sitemap.headers()['content-type']).toContain('application/xml');
  const sitemapText = await sitemap.text();
  expect(sitemapText).toContain('<urlset ');
  for (const path of ['/', '/terms', '/privacy'])
    expect(sitemapText).toContain(`<loc>${origin}${path}</loc>`);
  expect(sitemapText).not.toMatch(/https:\/\/donate\.tomys\.top\/(?:admin|auth\/complete)/);

  const llms = await request.get('/llms.txt');
  expect(llms.status()).toBe(200);
  expect(llms.headers()['content-type']).toContain('text/plain');
  const llmsText = await llms.text();
  expect(llmsText).toMatch(/^# Donate\n\n> /);
  for (const path of ['/', '/terms', '/privacy']) expect(llmsText).toContain(`${origin}${path}`);
});

test('public routes have matching canonical metadata and private routes opt out of indexing', async ({
  page,
}) => {
  for (const [path, title, description] of [
    ['/', '捐赠 TomyJan', '支持 TomyJan 的开源项目'],
    ['/terms', '用户协议 · 捐赠 TomyJan', '了解 Donate 网站、账号'],
    ['/privacy', '隐私政策 · 捐赠 TomyJan', '了解 Donate 网站及其登录'],
  ]) {
    await page.goto(path);
    await expect(page).toHaveTitle(title);
    await expect(page.locator('link[rel="canonical"]')).toHaveAttribute('href', `${origin}${path}`);
    await expect(page.locator('meta[name="description"]')).toHaveAttribute(
      'content',
      new RegExp(description),
    );
  }
  for (const path of ['/admin', '/auth/complete']) {
    const response = await page.goto(path);
    expect(response?.headers()['x-robots-tag']).toBe('noindex, nofollow');
    await expect(page.locator('link[rel="canonical"]')).toHaveCount(0);
  }
});

test('unknown paths remain 404 responses rather than valid SPA pages', async ({ request }) => {
  const response = await request.get('/this-page-does-not-exist');
  expect(response.status()).toBe(404);
  expect(response.headers()['content-type']).toContain('text/plain');
  expect(await response.text()).not.toContain('<!doctype html>');
});
