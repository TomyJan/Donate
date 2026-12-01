import { afterEach, expect, it } from 'vitest';
import { setCanonical, setDescription } from './seo';

afterEach(() => {
  document.head.querySelector('link[rel="canonical"]')?.remove();
  document.head.querySelector('meta[name="description"]')?.remove();
});

it('sets stable canonical URLs for public routes and removes them from private routes', () => {
  setCanonical('/terms');
  expect(document.head.querySelector('link[rel="canonical"]')).toHaveAttribute(
    'href',
    'https://donate.tomys.top/terms',
  );
  setCanonical('/');
  expect(document.head.querySelector('link[rel="canonical"]')).toHaveAttribute(
    'href',
    'https://donate.tomys.top/',
  );
  setCanonical(null);
  expect(document.head.querySelector('link[rel="canonical"]')).toBeNull();
});

it('updates and removes the page description without creating duplicate metadata', () => {
  setDescription('Terms');
  setDescription('Privacy');
  expect(document.head.querySelectorAll('meta[name="description"]')).toHaveLength(1);
  expect(document.head.querySelector('meta[name="description"]')).toHaveAttribute('content', 'Privacy');
  setDescription(null);
  expect(document.head.querySelector('meta[name="description"]')).toBeNull();
});
