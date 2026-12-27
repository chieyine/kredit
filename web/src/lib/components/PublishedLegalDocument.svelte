<script lang="ts">
	import DocumentLayout from './DocumentLayout.svelte';
	import type { WebsitePublication } from '$lib/website-content';
	let { publication }: { publication: WebsitePublication } = $props();
	const sections = $derived(
		publication.copy.sections.map((section, index) => ({ id: `section-${index + 1}`, title: section.heading }))
	);
	function pieces(text: string) {
		const out: { text: string; href: string | null }[] = [];
		for (const value of text.split(/(https?:\/\/[^\s)]+|[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,})/gi).filter(Boolean)) {
			if (/^https?:\/\//i.test(value)) {
				const clean = value.replace(/[.,;:!?]+$/, '');
				const trail = value.slice(clean.length);
				out.push({ text: clean, href: clean });
				if (trail) out.push({ text: trail, href: null });
			} else if (/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(value)) {
				out.push({ text: value, href: `mailto:${value}` });
			} else {
				out.push({ text: value, href: null });
			}
		}
		return out;
	}
</script>

<DocumentLayout
	title={publication.copy.title}
	description={publication.copy.introduction}
	version={publication.document_version!}
	effectiveDate={publication.effective_date!}
	{sections}
>
	{#each publication.copy.sections as section, index (index)}<section id={`section-${index + 1}`}>
			<h2>{section.heading}</h2>
			{#each section.body.split(/\n{2,}/) as paragraph, idx (idx)}<p>
					{#each pieces(paragraph) as piece, i (i)}{#if piece.href}<a href={piece.href} rel="noreferrer">{piece.text}</a
							>{:else}{piece.text}{/if}{/each}
				</p>{/each}
		</section>{/each}
</DocumentLayout>

<style>
	p {
		white-space: pre-line;
	}
</style>
