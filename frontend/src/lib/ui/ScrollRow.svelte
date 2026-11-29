<script lang="ts">
	import { ChevronLeft, ChevronRight } from '@lucide/svelte';
	import type { Snippet } from 'svelte';
	import type { HTMLAttributes } from 'svelte/elements';
	import IconButton from './IconButton.svelte';

	/**
	 * A sideways row without a heading of its own. With a mouse, an arrow appears at whichever end has
	 * more to show; on touch the row is simply swiped. (Rows with a heading use <Shelf>.)
	 */
	let {
		label,
		as = 'div',
		class: className = '',
		children,
		...rest
	}: { label: string; as?: 'div' | 'ol'; children: Snippet } & HTMLAttributes<HTMLElement> = $props();

	let row = $state<HTMLElement>();
	let back = $state(false);
	let forward = $state(false);

	function measure() {
		if (!row) return;
		back = row.scrollLeft > 1;
		forward = row.scrollLeft + row.clientWidth < row.scrollWidth - 1;
	}
	function move(direction: 1 | -1) {
		const still = matchMedia('(prefers-reduced-motion: reduce)').matches;
		row?.scrollBy({ left: direction * row.clientWidth * 0.8, behavior: still ? 'auto' : 'smooth' });
	}

	$effect(() => {
		if (!row) return;
		// Re-measure when the row is resized or its items change.
		const size = new ResizeObserver(measure);
		const items = new MutationObserver(measure);
		size.observe(row);
		items.observe(row, { childList: true, subtree: true });
		measure();
		return () => {
			size.disconnect();
			items.disconnect();
		};
	});
</script>

<div class="relative">
	<svelte:element this={as} bind:this={row} onscroll={measure} {...rest} class="shelf flex overflow-x-auto {className}">
		{@render children()}
	</svelte:element>
	{#if back}
		<div class="absolute top-1/2 left-0 hidden -translate-y-1/2 pointer-fine:block">
			<IconButton icon={ChevronLeft} label="Scroll {label} back" variant="surface" class="shadow-lg" onclick={() => move(-1)} />
		</div>
	{/if}
	{#if forward}
		<div class="absolute top-1/2 right-0 hidden -translate-y-1/2 pointer-fine:block">
			<IconButton icon={ChevronRight} label="Scroll {label} forward" variant="surface" class="shadow-lg" onclick={() => move(1)} />
		</div>
	{/if}
</div>
