<script lang="ts">
	import { ArrowDown, LoaderCircle } from '@lucide/svelte';
	import { onMount, type Snippet } from 'svelte';
	import { onLoadSynced, syncSources } from '#lib/sync.ts';

	/**
	 * Pull-to-refresh for touch screens: pull down from the top of the page, release past the threshold,
	 * every connected app is synced and then `onrefresh` runs (return a promise; the spinner stays until
	 * it settles). A slow sync lets go of the spinner and runs `onrefresh` again when it finishes.
	 * No effect with a mouse or when the page is scrolled.
	 * `onrefresh` also runs when the sync started by loading the app finishes.
	 *
	 *   <PullToRefresh onrefresh={load}>...page content...</PullToRefresh>
	 */
	let { onrefresh, children }: { onrefresh: () => Promise<unknown> | unknown; children: Snippet } = $props();

	const THRESHOLD = 72;
	/** The longest the spinner waits for the sync. */
	const PATIENCE_MS = 20_000;
	let pull = $state(0);
	let refreshing = $state(false);
	let startY = 0;
	let tracking = false;
	let root: HTMLDivElement;

	onMount(() => onLoadSynced(() => void onrefresh()));

	async function refresh() {
		let slow = false;
		const sync = syncSources();
		await Promise.race([sync, new Promise<void>((r) => setTimeout(() => ((slow = true), r()), PATIENCE_MS))]);
		await onrefresh();
		if (slow) void sync.then((ok) => ok && window.scrollY === 0 && root?.isConnected && onrefresh());
	}

	function start(e: TouchEvent) {
		if (refreshing || window.scrollY > 0 || document.body.style.overflow === 'hidden') return;
		startY = e.touches[0].clientY;
		tracking = true;
	}
	function move(e: TouchEvent) {
		if (!tracking) return;
		const dy = e.touches[0].clientY - startY;
		if (dy <= 0 || window.scrollY > 0) {
			pull = 0;
			return;
		}
		pull = Math.min(dy * 0.5, THRESHOLD * 1.5);
		if (e.cancelable && dy > 8) e.preventDefault();
	}
	async function end() {
		if (!tracking) return;
		tracking = false;
		if (pull >= THRESHOLD) {
			refreshing = true;
			pull = THRESHOLD * 0.7;
			try {
				await refresh();
			} finally {
				refreshing = false;
				pull = 0;
			}
		} else pull = 0;
	}

	$effect(() => {
		// touchmove must be non-passive to cancel the native overscroll while pulling.
		root.addEventListener('touchmove', move, { passive: false });
		return () => root.removeEventListener('touchmove', move);
	});
</script>

<div bind:this={root} role="presentation" ontouchstart={start} ontouchend={end} ontouchcancel={end}>
	<div
		class="pointer-events-none flex items-end justify-center overflow-hidden text-muted {pull === 0 ? 'transition-[height] duration-200' : ''}"
		style="height: {pull}px"
		aria-hidden={!refreshing}
	>
		<span class="mb-2 grid size-8 place-items-center rounded-full bg-raised ring-1 ring-line">
			{#if refreshing}
				<LoaderCircle class="size-4 animate-spin" />
			{:else}
				<ArrowDown class="size-4 transition-transform {pull >= THRESHOLD ? 'rotate-180' : ''}" />
			{/if}
		</span>
	</div>
	{@render children()}
</div>
