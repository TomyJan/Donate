export const SITE_ORIGIN = 'https://donate.tomys.top';

export function setCanonical(pathname: string | null) {
  const existing = document.head.querySelector<HTMLLinkElement>('link[rel="canonical"]');
  if (!pathname) {
    existing?.remove();
    return;
  }
  const link = existing ?? document.head.appendChild(document.createElement('link'));
  link.rel = 'canonical';
  link.href = `${SITE_ORIGIN}${pathname === '/' ? '/' : pathname}`;
}

export function setDescription(content: string | null) {
  const existing = document.head.querySelector<HTMLMetaElement>('meta[name="description"]');
  if (!content) {
    existing?.remove();
    return;
  }
  const meta = existing ?? document.head.appendChild(document.createElement('meta'));
  meta.name = 'description';
  meta.content = content;
}
