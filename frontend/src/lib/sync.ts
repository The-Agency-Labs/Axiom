// Reloading the app or pulling to refresh syncs every connected app (Jellyfin,
// AniList, Steam) before showing what is new.

import { get, post, readFresh } from './api.ts';

const POLL_MS = 1000;
const GIVE_UP_MS = 120_000;

let current: Promise<boolean> | null = null;

async function run() {
	try {
		let { running } = await post<{ running: boolean }>('/sources/sync');
		const until = Date.now() + GIVE_UP_MS;
		while (running && Date.now() < until) {
			await new Promise((r) => setTimeout(r, POLL_MS));
			({ running } = await get<{ running: boolean }>('/sources/sync'));
		}
		// What the service worker saved may predate the sync: ask the server first.
		readFresh();
		return true;
	} catch {
		return false; // offline or the server is unreachable: show what is saved
	}
}

/** Sync now, or join the sync already going. Resolves true once the server answered. */
export function syncSources() {
	current ??= run().finally(() => (current = null));
	return current;
}

const listeners = new Set<() => void>();
/** Call `fn` when the sync started by loading the app is done. Returns an unsubscribe. */
export function onLoadSynced(fn: () => void) {
	listeners.add(fn);
	return () => void listeners.delete(fn);
}

/** The sync for a (re)load of the app. The page is only re-read if it hasn't been scrolled. */
export async function syncOnLoad() {
	if ((await syncSources()) && window.scrollY === 0) listeners.forEach((fn) => fn());
}
