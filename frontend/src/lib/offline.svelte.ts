// Connectivity state plus the offline write queue.
//
// Queue design
// - Only safe, replayable taps are queued (see QUEUEABLE): mark episode(s), +/- progress step,
//   status/score/notes change on an existing entry. Everything else needs a connection.
// - Items live in IndexedDB (`axiom` / `queue`), so they survive reloads and app restarts.
// - Replay is strictly in order (FIFO) and single-flight (a Web Lock keeps two tabs from replaying
//   the same queue). It stops and keeps the item whenever the server didn't judge the change
//   (network error, signed out, rate limit, server error) and tries again shortly. A refusal means
//   the change conflicts with reality (deleted entry, invalid state): the item is dropped and a
//   toast tells the user.
// - Each item belongs to the user who made it and is only ever sent as that user.
// - `net.pending` drives the pending indicator; `onSynced()` lets pages reload after a replay.

import { ApiError, Declined, replay } from './api.ts';
import { auth } from './auth.svelte.ts';
import { toast } from './toast.svelte.ts';

export interface QueuedWrite {
	id?: number;
	method: 'POST' | 'PATCH' | 'PUT' | 'DELETE';
	path: string;
	body?: unknown;
	label: string;
	at: number;
	/** Who made the change. Items queued before this was recorded have none. */
	user?: string;
	/** How often the server failed on it with a 500. */
	failures?: number;
}

/** Paths that are safe to defer and replay in order. */
const QUEUEABLE: [string, RegExp][] = [
	['POST', /^\/library\/[a-z_]+\/\d+\/step$/], // progress step
	['POST', /^\/library$/], // status / score / notes / progress on an entry
	['POST', /^\/anime\/[^/]+\/[^/]+\/episodes$/], // anime episodes
	['POST', /^\/shows\/[^/]+\/[^/]+\/seasons\/\d+\/episodes$/], // tv episodes
	['PUT', /^\/books\/\d+\/notes$/], // Triple P + Reflect notes
	['POST', /^\/library\/[a-z_]+\/\d+\/watches$/] // movie (re)watch
];

export const isQueueable = (method: string, path: string) =>
	QUEUEABLE.some(([m, re]) => m === method && re.test(path.split('?')[0]));

export const net = $state({
	online: typeof navigator === 'undefined' ? true : navigator.onLine,
	pending: 0,
	syncing: false,
	items: [] as QueuedWrite[]
});

// --- IndexedDB (minimal promise wrapper) --------------------------------------------------------

let dbPromise: Promise<IDBDatabase> | null = null;

function openDb() {
	dbPromise ??= new Promise<IDBDatabase>((resolve, reject) => {
		const req = indexedDB.open('axiom', 1);
		req.onupgradeneeded = () => req.result.createObjectStore('queue', { keyPath: 'id', autoIncrement: true });
		req.onsuccess = () => resolve(req.result);
		req.onerror = () => reject(req.error);
	});
	return dbPromise;
}

async function tx<T>(mode: IDBTransactionMode, run: (store: IDBObjectStore) => IDBRequest<T>): Promise<T> {
	const db = await openDb();
	return new Promise<T>((resolve, reject) => {
		const request = run(db.transaction('queue', mode).objectStore('queue'));
		request.onsuccess = () => resolve(request.result);
		request.onerror = () => reject(request.error);
	});
}

async function refresh() {
	try {
		const all = (await tx('readonly', (s) => s.getAll())) as QueuedWrite[];
		net.items = all.filter((item) => !item.user || item.user === auth.username);
		net.pending = net.items.length;
	} catch {
		/* IndexedDB unavailable (private mode): the queue is simply empty */
	}
}

export async function enqueue(write: Omit<QueuedWrite, 'at' | 'id' | 'user' | 'failures'>) {
	await tx('readwrite', (s) => s.add({ ...write, at: Date.now(), user: auth.username ?? undefined }));
	await refresh();
	// Online with a queue (a replay under way or stalled): send this one too.
	if (net.online) void syncQueue();
}

export async function clearQueue() {
	try {
		await tx('readwrite', (s) => s.clear());
	} catch {
		/* nothing to clear */
	}
	await refresh();
}

// --- Replay -------------------------------------------------------------------------------------

const syncedListeners = new Set<() => void>();
/** Call `fn` after queued writes were replayed (e.g. to reload the page's data). Returns an unsubscribe. */
export function onSynced(fn: () => void) {
	syncedListeners.add(fn);
	return () => syncedListeners.delete(fn);
}

/** A change the server keeps failing on is given up after this many tries. */
const MAX_FAILURES = 5;
const RETRY_MS = 30_000;

let retry: ReturnType<typeof setTimeout> | undefined;
function retryLater() {
	retry ??= setTimeout(() => {
		retry = undefined;
		void syncQueue();
	}, RETRY_MS);
}

/** True when a failed replay says nothing about the change itself, so it must be kept. */
async function keep(item: QueuedWrite, e: unknown) {
	// No answer from the server, or one that isn't ours (a sign-in page of a public network).
	if (!(e instanceof ApiError)) return true;
	if (e.status === 401) {
		toast('Sign in again to sync your changes', { kind: 'info' });
		auth.username = null; // the app goes to the sign-in page; the queue waits
		return true;
	}
	if (e.status === 500) {
		const failures = (item.failures ?? 0) + 1;
		await tx('readwrite', (s) => s.put({ ...item, failures }));
		return failures < MAX_FAILURES;
	}
	return [403, 408, 429].includes(e.status) || e.status > 500;
}

async function drain() {
	let sent = 0;
	let last: number | undefined;
	try {
		for (;;) {
			// Read afresh each time: taps made during the replay join the end.
			await refresh();
			const item = net.items[0];
			// (The same item twice means it couldn't be removed: stop rather than resend it.)
			if (!net.online || !auth.username || !item || item.id === last) break;
			net.syncing = true;
			try {
				await replay(item.method, item.path, item.body);
				sent++;
			} catch (e) {
				if (await keep(item, e)) {
					if (auth.username) retryLater();
					break;
				}
				// The server refused it: conflict or invalid now. Drop it and say so,
				// unless the user was asked and chose to drop it.
				if (!(e instanceof Declined))
					toast(`Couldn't sync "${item.label}": ${e instanceof Error ? e.message : 'rejected'}`, {
						kind: 'error',
						duration: 7000
					});
			}
			last = item.id;
			await tx('readwrite', (s) => s.delete(item.id!));
		}
	} finally {
		net.syncing = false;
		await refresh();
	}
	if (sent > 0) {
		toast(sent === 1 ? 'Synced 1 offline change' : `Synced ${sent} offline changes`, { kind: 'success' });
		syncedListeners.forEach((fn) => fn());
	}
}

let chain: Promise<unknown> = Promise.resolve();

/**
 * Replay the queue now. Single-flight across tabs: a call made during a replay runs after it, so
 * nothing queued in between is left behind.
 */
export function syncQueue(): Promise<unknown> {
	const run = () => drain().catch(() => {});
	if (typeof navigator !== 'undefined' && navigator.locks) {
		return navigator.locks.request('axiom-queue', run);
	}
	return (chain = chain.then(run));
}

let started = false;
/** Wire up online/offline events and replay anything left over from last time. */
export function initOffline() {
	if (started || typeof window === 'undefined') return;
	started = true;
	net.online = navigator.onLine;
	window.addEventListener('online', () => {
		net.online = true;
		syncQueue();
	});
	window.addEventListener('offline', () => (net.online = false));
	document.addEventListener('visibilitychange', () => {
		if (document.visibilityState === 'visible') syncQueue();
	});
	syncQueue();
}
