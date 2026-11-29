<script lang="ts">
	import type { Snippet } from 'svelte';
	import ScrollRow from './ScrollRow.svelte';

	/**
	 * Row of <Chip>s that slides sideways (the row only, never the page; it can't be dragged
	 * up or down). `sticky` pins it under the safe area while the page scrolls.
	 */
	let {
		sticky = true,
		label = 'Filters',
		class: className = '',
		children
	}: { sticky?: boolean; label?: string; class?: string; children: Snippet } = $props();
</script>

<div
	role="group"
	aria-label={label}
	class="z-20 -mx-4 bg-canvas/90 px-4 py-2 backdrop-blur-xl sm:-mx-6 sm:px-6 lg:-mx-10 lg:px-10 {sticky
		? 'sticky top-(--topbar) lg:top-(--safe-top)'
		: ''} {className}"
>
	<ScrollRow {label} class="gap-2 overflow-y-hidden">
		{@render children()}
	</ScrollRow>
</div>
