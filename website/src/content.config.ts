import { defineCollection } from 'astro:content';
import { docsLoader } from '@astrojs/starlight/loaders';
import { docsSchema } from '@astrojs/starlight/schema';

export const collections = {
	docs: defineCollection({
		loader: docsLoader({
			// Astro's default slugifier drops dots from immutable version paths.
			generateId: ({ entry }) => entry
				.replace(/\.mdx?$/, '').replace(/\/index$/, ''),
		}),
		schema: docsSchema(),
	}),
};
