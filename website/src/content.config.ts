import { existsSync } from 'node:fs';
import { defineCollection } from 'astro:content';
import { docsLoader } from '@astrojs/starlight/loaders';
import { docsSchema } from '@astrojs/starlight/schema';

// Publication stages pages under their route. Keep the working-tree docs
// under /docs/ too, leaving the site root to the homepage in local previews.
const published = existsSync(new URL('./generated/routes.json', import.meta.url));
export const collections = {
	docs: defineCollection({
		loader: docsLoader({
			// Astro's default slugifier drops dots from immutable version paths.
			generateId: ({ entry }) => (published ? entry : `docs/${entry}`)
				.replace(/\.mdx?$/, '').replace(/\/index$/, ''),
		}),
		schema: docsSchema(),
	}),
};
