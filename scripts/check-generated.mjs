import { createHash } from 'node:crypto';
import { readdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { pnpm } from './process.mjs';

function snapshot() {
  const paths = [
    '.env.example',
    'api/openapi.json',
    'web/public/llms.txt',
    'web/public/robots.txt',
    'web/public/sitemap.xml',
    'web/src/generated/api.ts',
  ];
  for (const name of readdirSync('internal/storage/dbgen')) paths.push(join('internal/storage/dbgen', name));
  return paths.sort().map((path) => [path, createHash('sha256').update(readFileSync(path)).digest('hex')]);
}
function checkDiscoveryFiles() {
  const robots = readFileSync('web/public/robots.txt', 'utf8');
  if (!robots.includes('Sitemap: https://donate.tomys.top/sitemap.xml'))
    throw new Error('robots.txt must reference the canonical sitemap');
  if (!/^User-agent: \*\s+Allow: \/\s*$/m.test(robots) || /^(?:Disallow|Allow):\s*$/m.test(robots))
    throw new Error('robots.txt must preserve public crawling with valid, non-empty rules');
  const sitemap = readFileSync('web/public/sitemap.xml', 'utf8');
  if (!sitemap.startsWith('<?xml') || !sitemap.includes('<urlset ') || !sitemap.includes('</urlset>'))
    throw new Error('sitemap.xml is missing its XML root or public home URL');
  const publicURLs = ['https://donate.tomys.top/', 'https://donate.tomys.top/terms', 'https://donate.tomys.top/privacy'];
  const sitemapURLs = [...sitemap.matchAll(/<loc>([^<]+)<\/loc>/g)].map((match) => match[1]);
  if (JSON.stringify(sitemapURLs) !== JSON.stringify(publicURLs))
    throw new Error(`sitemap.xml URLs must match the public canonical routes: ${sitemapURLs.join(', ')}`);
  const llms = readFileSync('web/public/llms.txt', 'utf8');
  if (!llms.startsWith('# Donate\n\n> ') || !llms.includes('## Public pages'))
    throw new Error('llms.txt must follow the site heading, summary and section structure');
  const llmsURLs = [...new Set(llms.match(/https:\/\/donate\.tomys\.top[^)\s]*/g) ?? [])].sort();
  if (JSON.stringify(llmsURLs) !== JSON.stringify([...publicURLs].sort()))
    throw new Error(`llms.txt links must match public canonical routes: ${llmsURLs.join(', ')}`);
}
checkDiscoveryFiles();
const before = JSON.stringify(snapshot());
pnpm(['generate']);
if (JSON.stringify(snapshot()) !== before)
  throw new Error('Generated contracts or queries drifted. Run pnpm generate and commit the results.');
console.log('Generated contracts and queries are current.');
