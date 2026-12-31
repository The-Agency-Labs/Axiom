<script lang="ts">
	import { LayoutGrid, Plus, Search, SearchX, X } from '@lucide/svelte';
	import { page } from '$app/state';
	import { get, qs } from '#lib/api.ts';
	import Cover from '#lib/components/Cover.svelte';
	import SectionHead from '#lib/components/library/SectionHead.svelte';
	import TrackSheet from '#lib/components/library/TrackSheet.svelte';
	import { isMediaType, MEDIA, NO_STATUS, SOURCE_NAMES, titleHref } from '#lib/media.ts';
	import { net } from '#lib/offline.svelte.ts';
	import { enabledTypes } from '#lib/settings.svelte.ts';
	import type { MediaType, SearchResult } from '#lib/types.ts';
	import { Button, Chip, ChipRow, EmptyState, IconButton, ListRow, Skeleton, StatusBadge } from '#lib/ui/index.ts';

	interface SearchPage {
		results?: SearchResult[];
		page?: number;
		total_pages?: number;
		/** Types whose provider could not be asked ("All" only). */
		failed?: MediaType[];
	}

	const types = $derived(enabledTypes());
	const initial = page.url.searchParams.get('type') ?? '';
	/** 'all' (the default) searches every enabled type at once; a type chip narrows it. */
	let type = $state<MediaType | 'all'>(isMediaType(initial) ? initial : 'all');
	let query = $state(page.url.searchParams.get('q') ?? '');
	let results = $state<SearchResult[] | null>(null);
	let pages = $state({ page: 1, total: 1 });
	let loading = $state(false);
	let error = $state(false);
	let failed = $state<MediaType[]>([]);
	let trackFor = $state<SearchResult | null>(null);
	let trackOpen = $state(false);
	let seq = 0;
	let asking: AbortController | undefined;

	// Fall back to the first enabled type when the remembered one is switched off.
	$effect(() => {
		if (types.length && type !== 'all' && !types.includes(type)) type = 'all';
	});

	const key = (r: SearchResult) => `${r.media_type}:${r.source}:${r.media_id}`;

	/** How many pages with nothing new are skipped in one go. */
	const MAX_EMPTY_PAGES = 3;

	async function run(next = 1) {
		const q = query.trim();
		const mine = ++seq;
		asking?.abort(); // an older search would only hold up this one
		asking = new AbortController();
		const { signal } = asking;
		if (!q) {
			results = null;
			loading = false;
			error = false;
			failed = [];
			return;
		}
		loading = true;
		error = false;
		try {
			const before = next > 1 ? (results ?? []) : [];
			// A title can come back on a later page (two seasons of one show): keep the first.
			const seen = new Set(before.map(key));
			const fresh: SearchResult[] = [];
			let at = next;
			let total: number;
			for (;;) {
				const data = await get<SearchPage>(
					'/search' + qs({ media_type: type, q, page: at, types: type === 'all' ? types.join(',') : undefined }),
					undefined,
					signal
				);
				if (mine !== seq) return;
				total = data.total_pages ?? 1;
				if (at === next) failed = data.failed ?? [];
				for (const raw of data.results ?? []) {
					const r = { ...raw, media_type: raw.media_type ?? (type === 'all' ? 'tv' : type) };
					if (seen.has(key(r))) continue;
					seen.add(key(r));
					fresh.push(r);
				}
				// A page can be empty once other types' titles are left out: look a little further.
				if (fresh.length || at >= total || at >= next + MAX_EMPTY_PAGES) break;
				at++;
			}
			results = [...before, ...fresh];
			pages = { page: at, total };
		} catch {
			if (mine !== seq) return;
			error = true;
			if (next === 1) {
				results = [];
				failed = [];
			}
		} finally {
			if (mine === seq) loading = false;
		}
	}

	// Debounced as you type; type chips re-run it at once.
	$effect(() => {
		void type;
		const q = query;
		try {
			history.replaceState(history.state, '', `/search${qs({ type, q })}`);
		} catch {
			/* router not ready */
		}
		if (!q.trim()) {
			void run();
			return;
		}
		loading = true;
		const timer = setTimeout(() => run(), 250);
		return () => clearTimeout(timer);
	});

	let input: HTMLInputElement;
	$effect(() => {
		if (matchMedia('(pointer: fine)').matches) input?.focus();
	});

	/** Results shown in "All" per type before "View all" switches to that type's filter. */
	const SECTION_SIZE = 5;
	/** "All" results grouped by type; types come in the order of their best match. */
	const sections = $derived.by(() => {
		const groups = new Map<MediaType, SearchResult[]>();
		for (const r of results ?? []) {
			const list = groups.get(r.media_type);
			if (list) list.push(r);
			else groups.set(r.media_type, [r]);
		}
		return [...groups].map(([t, list]) => ({
			type: t,
			items: list.slice(0, SECTION_SIZE),
			more: list.length > SECTION_SIZE || pages.total > 1
		}));
	});

	/** "Anime and Books": the types missing from an "All" search. */
	const missing = $derived(new Intl.ListFormat('en', { type: 'conjunction' }).format(failed.map((t) => MEDIA[t]?.plural ?? t)));

	const what = $derived(type === 'all' ? 'everything' : MEDIA[type].plural.toLowerCase());
	// The romanized title is the subtitle; this goes under it. No type label: the filter or the section heading already says it.
	const origin = (r: SearchResult) => [r.release_year, SOURCE_NAMES[r.source] ?? r.source].filter(Boolean).join(' · ');
</script>

<svelte:head><title>Search · Axiom</title></svelte:head>

<h1 class="sr-only">Search</h1>

<form
	role="search"
	onsubmit={(e) => {
		e.preventDefault();
		run();
	}}
	class="relative"
>
	<Search class="pointer-events-none absolute top-1/2 left-4 size-5 -translate-y-1/2 text-faint" />
	<input
		bind:this={input}
		bind:value={query}
		type="search"
		enterkeyhint="search"
		autocomplete="off"
		aria-label="Search {what}"
		placeholder="Search {what}"
		class="h-12 w-full rounded-2xl border border-line bg-surface pr-12 pl-12 outline-none transition focus:border-line-strong focus:ring-4 focus:ring-ink/5"
	/>
	{#if query}
		<button
			type="button"
			class="absolute top-0.5 right-0.5 grid size-11 place-items-center rounded-full text-faint hover:text-ink"
			aria-label="Clear"
			onclick={() => {
				query = '';
				input?.focus();
			}}><X class="size-5" /></button
		>
	{/if}
</form>

<ChipRow label="Filter by type">
	<Chip selected={type === 'all'} icon={LayoutGrid} onclick={() => (type = 'all')}>All</Chip>
	{#each types as t (t)}
		{@const m = MEDIA[t]}
		<Chip selected={type === t} icon={m.icon} color={m.accent} onclick={() => (type = t)}>{m.plural}</Chip>
	{/each}
</ChipRow>

<div class="mt-2">
	{#if net.online && type === 'all' && failed.length && results !== null}
		<p class="mb-3 flex items-center justify-between gap-3 rounded-[var(--radius-card)] border border-line bg-surface px-4 py-1.5 text-[0.8125rem] text-muted" role="status">
			{missing} couldn't be searched right now.
			<Button size="sm" class="shrink-0" loading={loading} onclick={() => run()}>Retry</Button>
		</p>
	{/if}
	{#if !net.online}
		<EmptyState icon={SearchX} title="You are offline" description="Search needs a connection. Your library still works." />
	{:else if results === null && !loading}
		<EmptyState icon={Search} title="Find something to track" description="Search {what} by title." class="py-16" />
	{:else if results === null || (loading && !results?.length)}
		<div class="space-y-1" aria-busy="true">
			{#each Array(6) as _, i (i)}
				<div class="flex items-center gap-3 px-4 py-2.5">
					<Skeleton class="aspect-[2/3] w-12 shrink-0" />
					<div class="flex-1"><Skeleton shape="text" lines={2} /></div>
				</div>
			{/each}
		</div>
	{:else if results.length === 0}
		<EmptyState
			icon={SearchX}
			title={error ? 'Search failed' : `No results for "${query}"`}
			description={error ? 'The provider may be down or rate-limited. Try again in a moment.' : 'Check the spelling or try a different filter.'}
		>
			{#snippet actions()}{#if error}<Button variant="primary" onclick={() => run()}>Retry</Button>{/if}{/snippet}
		</EmptyState>
	{:else}
		{#if type === 'all'}
			<div class="space-y-5 {loading ? 'opacity-60' : ''}">
				{#each sections as sec (sec.type)}
					{@const m = MEDIA[sec.type]}
					<section>
						<SectionHead
							title={m?.plural ?? sec.type}
							icon={m?.icon}
							accent={m?.accent}
							onclick={sec.more ? () => (type = sec.type) : undefined}
						/>
						<ul class="divide-y divide-line overflow-hidden rounded-[var(--radius-card)] border border-line bg-surface">
							{#each sec.items as r (key(r))}{@render row(r)}{/each}
						</ul>
					</section>
				{/each}
			</div>
		{:else}
			<ul class="divide-y divide-line overflow-hidden rounded-[var(--radius-card)] border border-line bg-surface {loading ? 'opacity-60' : ''}">
				{#each results as r (key(r))}{@render row(r)}{/each}
			</ul>
		{/if}
		{#if type !== 'all' && pages.page < pages.total}
			<div class="mt-3 flex justify-center">
				<Button loading={loading} onclick={() => run(pages.page + 1)}>Load more</Button>
			</div>
		{/if}
	{/if}
</div>

{#snippet row(r: SearchResult)}
	<li class="flex items-center pr-2">
		<ListRow
			href={r.library ? titleHref(r, r.library.media_type, r.library.entry_id) : titleHref(r, r.media_type)}
			title={r.title} wrap chevron={false} subtitle={r.native_title || origin(r)} class="min-w-0 flex-1">
			{#snippet below()}
				{#if r.native_title}<span class="block text-xs text-faint {r.library ? 'mb-1.5' : ''}">{origin(r)}</span>{/if}
				{#if r.library}
					{#if NO_STATUS.has(r.library.media_type)}
						<span class="inline-flex rounded-full border border-line bg-surface px-2.5 py-1 text-xs font-medium text-muted">In library</span>
					{:else}
						<StatusBadge status={r.library.status} />
					{/if}
				{/if}
			{/snippet}
			{#snippet leading()}
				<Cover src={r.image} title={r.title} type={r.media_type} class="aspect-[2/3] w-12 shrink-0 rounded-lg" />
			{/snippet}
		</ListRow>
		{#if !r.library}
			<IconButton
				icon={Plus}
				label="Track {r.title}"
				variant="surface"
				onclick={() => {
					trackFor = r;
					trackOpen = true;
				}}
			/>
		{/if}
	</li>
{/snippet}

<TrackSheet
	bind:open={trackOpen}
	result={trackFor}
	ontracked={(r, entry) =>
		(results = (results ?? []).map((x) =>
			key(x) === key(r) ? { ...x, library: { entry_id: entry.id, status: entry.status, media_type: entry.media_type ?? r.media_type } } : x
		))}
/>
