import { useEffect, useMemo, useState, useSyncExternalStore } from "react";
import type { Issue } from "@skyhook-io/k8s-ui";
import { getApiBase } from "../../api/config";
import { useAuthMe, useClusterInfo, useRadarVersion } from "../../api/client";

// "Started since you last checked": which issues on the list began after the
// last time this person looked at the Issues list on this cluster, in this
// browser.
//
// first_seen reads "active at least since": some anchors, such as an Event's
// first timestamp, restart while a problem goes on. So an issue is called new
// only when all of these hold:
//   - its namespace (or, cluster-scoped, every namespace) was shown in a
//     complete list during the last visit: not capped, no unchecked source,
//     and read with the same visibility as now, so widened permissions can't
//     make an issue that was there all along look new,
//   - it wasn't on the lists of that visit,
//   - its onset is known for every signal it groups, and is after the latest
//     of those looks that covered it.
//
// A visit is a stretch of time with the Issues list on screen. It ends once the
// list has been away (another page, a hidden tab, Radar closed) for
// VISIT_GAP_MS; its lists then become the ones the next visit compares
// against. The record lives in this browser, per Radar address,
// kubeconfig context, signed-in user and Radar version: people sharing an
// in-cluster Radar never share it, and an upgrade starts over, since new
// detectors can list problems that were already there. Where storage is blocked
// it lives in memory, so a reload starts again and nothing is called new.

export const VISIT_GAP_MS = 30 * 60_000;
export const HEARTBEAT_MS = 60_000;
// The anchor is the browser's clock and first_seen the cluster's. An issue
// that started this close to the anchor isn't called new, so a skewed clock
// can't mark an issue the person was already looking at.
export const ONSET_MARGIN_MS = 5 * 60_000;
// Hashed ids listed during one visit. Past this, further ids aren't kept and
// the lists stop counting as complete.
export const MAX_LISTED_IDS = 2000;

/** When complete lists last showed every namespace, and each single namespace, read with visibility `vis`. */
export interface ListCover {
  vis?: string;
  allAt?: number;
  nsAt?: Record<string, number>;
}

/** What the person's permissions let the list show, as one comparable value. */
export function visibilityKey(visibility: { state?: string; impact?: string } | undefined, protectedScope?: string): string {
  if (protectedScope) return JSON.stringify([visibility?.state ?? "", visibility?.impact ?? "", protectedScope]);
  return visibility ? JSON.stringify([visibility.state ?? "", visibility.impact ?? ""]) : "";
}

export interface VisitRecord {
  /** Last time Radar was seen visible on this cluster, ms since epoch. */
  lastActiveAt: number;
  /** When the person last saw the list, in the last visit that showed it. */
  anchor?: number;
  /** Hashed ids of the issues that visit listed, and what its lists covered. */
  prev?: string[];
  prevCover?: ListCover;
  /** The same for this visit, so far. */
  cur?: string[];
  curCover?: ListCover;
  curListedAt?: number;
  /** The anchor whose row the person closed. */
  closedAnchor?: number;
}

/** Moves the record to `now`: the same visit, or a new one after a gap. */
export function advanceVisit(record: VisitRecord | undefined, now: number): VisitRecord {
  if (!record) return { lastActiveAt: now };
  if (now - record.lastActiveAt <= VISIT_GAP_MS) {
    return { ...record, lastActiveAt: Math.max(record.lastActiveAt, now) };
  }
  if (record.curListedAt === undefined) {
    // No list loaded during that visit: compare against the last one that did.
    const { anchor, prev, prevCover, closedAnchor } = record;
    return { lastActiveAt: now, anchor, prev, prevCover, closedAnchor };
  }
  return { lastActiveAt: now, anchor: record.curListedAt, prev: record.cur ?? [], prevCover: record.curCover };
}

/**
 * Records one list the person was shown: its issue ids, and, when it was
 * complete, the namespaces it covered (`namespaces` empty means all of them).
 * `at` is when the list was fetched, which is the cluster state it shows: a
 * cached list shown again, or kept through failed refreshes, is no newer look.
 */
export function noteListed(
  record: VisitRecord,
  ids: readonly string[],
  at: number,
  list: { namespaces: readonly string[]; complete: boolean; visibility: string },
): VisitRecord {
  const cur = record.cur ?? [];
  const seen = new Set(cur);
  const added: string[] = [];
  let overflow = false;
  for (const id of ids) {
    const h = hashId(id);
    if (seen.has(h)) continue;
    if (seen.size >= MAX_LISTED_IDS) {
      overflow = true;
      break;
    }
    seen.add(h);
    added.push(h);
  }
  // Coverage read with other permissions isn't comparable: start it again.
  let curCover = record.curCover && (record.curCover.vis ?? "") === list.visibility ? record.curCover : undefined;
  const later = (t: number | undefined) => Math.max(t ?? 0, at);
  if (list.complete && !overflow) {
    curCover = { ...curCover, vis: list.visibility };
    if (list.namespaces.length === 0) curCover = { ...curCover, allAt: later(curCover.allAt) };
    else curCover = { ...curCover, nsAt: { ...curCover.nsAt, ...Object.fromEntries(list.namespaces.map((ns) => [ns, later(curCover?.nsAt?.[ns])])) } };
  }
  return { ...record, cur: added.length ? [...cur, ...added] : cur, curCover, curListedAt: later(record.curListedAt) };
}

export interface LastLook {
  listed: ReadonlySet<string>;
  cover: ListCover | undefined;
  /** visibilityKey of the list shown now. */
  visibility: string;
}

/** The last time a complete list, read with the same visibility, could have shown this issue, if any. */
export function lastLookAt(
  issue: Pick<Issue, "namespace">,
  cover: ListCover | undefined,
  visibility: string,
): number | undefined {
  if ((cover?.vis ?? "") !== visibility) return undefined;
  const times = [cover?.allAt, issue.namespace ? cover?.nsAt?.[issue.namespace] : undefined].filter(
    (t): t is number => typeof t === "number",
  );
  return times.length ? Math.max(...times) : undefined;
}

/** Whether an issue started after the last look that could have shown it, as far as Radar can tell. */
export function startedSince(
  issue: Pick<Issue, "id" | "namespace" | "first_seen" | "onset_unknown" | "onset_coverage">,
  last: LastLook,
): boolean {
  const lookedAt = lastLookAt(issue, last.cover, last.visibility);
  if (lookedAt === undefined) return false;
  if (last.listed.has(hashId(issue.id))) return false;
  if (!issue.first_seen || issue.onset_unknown) return false;
  if ((issue.onset_coverage?.unknown ?? 0) > 0) return false;
  const onset = Date.parse(issue.first_seen);
  return Number.isFinite(onset) && onset > lookedAt + ONSET_MARGIN_MS;
}

// FNV-1a, 32-bit. A collision only hides an issue from the count.
export function hashId(id: string): string {
  let h = 0x811c9dc5;
  for (let i = 0; i < id.length; i++) {
    h ^= id.charCodeAt(i);
    h = Math.imul(h, 0x01000193);
  }
  return (h >>> 0).toString(36);
}

/** "today 14:05", "Fri 18:40" within the week, "Nov 3, 18:40" before that (in the reader's locale). */
export function formatVisitTime(anchor: number, now: number, locale?: string): string {
  const at = new Date(anchor);
  const time = at.toLocaleTimeString(locale, { hour: "numeric", minute: "2-digit" });
  const today = new Date(now);
  if (at.toDateString() === today.toDateString()) return `today ${time}`;
  if (now - anchor < 6 * 24 * 3600_000) {
    return `${at.toLocaleDateString(locale, { weekday: "short" })} ${time}`;
  }
  return `${at.toLocaleDateString(locale, { month: "short", day: "numeric" })}, ${time}`;
}

// ---- Storage ----------------------------------------------------------------

const RECORD_PREFIX = "radar:since-last-visit:";
const OFF_PREFIX = "radar:since-last-visit:off:";
const CLOUD_PREFIX = "radar:since-last-visit:cloud:";
// Records for a cluster, person or Radar version not seen in this long are
// dropped: every upgrade and every context starts a record of its own.
export const RECORD_MAX_AGE_MS = 30 * 24 * 60 * 60_000;
// The Radar Cloud sentence is shown on this many visits, then not again.
export const CLOUD_SENTENCE_VISITS = 3;

function readStorage(): Storage | undefined {
  try {
    const s = window.localStorage;
    s.getItem("");
    return s;
  } catch {
    return undefined;
  }
}

const listeners = new Set<() => void>();
const parsed = new Map<string, { raw: string | undefined; value: VisitRecord | undefined }>();

// Values whose write didn't reach storage: blocked storage, or a full one.
// They win for the life of the page; storage answers everything else, so
// another tab's writes show up here.
const memory = new Map<string, string>();

function getRaw(key: string): string | undefined {
  const unsaved = memory.get(key);
  if (unsaved !== undefined) return unsaved;
  try {
    return readStorage()?.getItem(key) ?? undefined;
  } catch {
    return undefined;
  }
}

function setRaw(key: string, value: string) {
  const s = readStorage();
  try {
    if (!s) throw new Error("no storage");
    s.setItem(key, value);
    memory.delete(key);
  } catch {
    memory.set(key, value);
    // Don't leave an older value behind for the next page load to trust.
    try {
      s?.removeItem(key);
    } catch { /* nothing more to do */ }
  }
}

function emit() {
  for (const l of listeners) l();
}

function parseRecord(raw: string | undefined): VisitRecord | undefined {
  if (!raw) return undefined;
  try {
    const v: unknown = JSON.parse(raw);
    if (!v || typeof v !== "object") return undefined;
    const r = v as Record<string, unknown>;
    if (typeof r.lastActiveAt !== "number") return undefined;
    const ids = (x: unknown) => (Array.isArray(x) ? x.filter((s): s is string => typeof s === "string") : undefined);
    const num = (x: unknown) => (typeof x === "number" ? x : undefined);
    const cover = (x: unknown): ListCover | undefined => {
      if (!x || typeof x !== "object") return undefined;
      const c = x as Record<string, unknown>;
      const nsAt =
        c.nsAt && typeof c.nsAt === "object"
          ? Object.fromEntries(Object.entries(c.nsAt).filter((e): e is [string, number] => typeof e[1] === "number"))
          : undefined;
      return { vis: typeof c.vis === "string" ? c.vis : undefined, allAt: num(c.allAt), nsAt };
    };
    return {
      lastActiveAt: r.lastActiveAt,
      anchor: num(r.anchor),
      prev: ids(r.prev),
      prevCover: cover(r.prevCover),
      cur: ids(r.cur),
      curCover: cover(r.curCover),
      curListedAt: num(r.curListedAt),
      closedAnchor: num(r.closedAnchor),
    };
  } catch {
    return undefined;
  }
}

export function readVisit(key: string): VisitRecord | undefined {
  const raw = getRaw(RECORD_PREFIX + key);
  const cached = parsed.get(key);
  if (cached && cached.raw === raw) return cached.value;
  const value = parseRecord(raw);
  parsed.set(key, { raw, value });
  return value;
}

export function updateVisit(key: string, change: (r: VisitRecord | undefined) => VisitRecord | undefined) {
  const before = readVisit(key);
  const after = change(before);
  if (!after || after === before) return;
  setRaw(RECORD_PREFIX + key, JSON.stringify(after));
  emit();
}

/** Drops visit records last active more than RECORD_MAX_AGE_MS before now. */
export function pruneVisitRecords(now: number) {
  const s = readStorage();
  if (!s) return;
  const stale: string[] = [];
  try {
    for (let i = 0; i < s.length; i++) {
      const key = s.key(i);
      if (!key?.startsWith(RECORD_PREFIX) || key.startsWith(OFF_PREFIX) || key.startsWith(CLOUD_PREFIX)) continue;
      const record = parseRecord(s.getItem(key) ?? undefined);
      if (!record || now - record.lastActiveAt > RECORD_MAX_AGE_MS) stale.push(key);
    }
    for (const key of stale) s.removeItem(key);
  } catch { /* nothing to prune */ }
  for (const key of stale) parsed.delete(key.slice(RECORD_PREFIX.length));
}

function cloudVisits(user: string): number[] {
  try {
    const v: unknown = JSON.parse(getRaw(CLOUD_PREFIX + user) ?? "[]");
    return Array.isArray(v) ? v.filter((x): x is number => typeof x === "number") : [];
  } catch {
    return [];
  }
}

/** Whether the row's Radar Cloud sentence may show on the visit since `anchor`: one of the first few, or one it already showed on. */
export function cloudSentenceAllowed(user: string, anchor: number): boolean {
  const seen = cloudVisits(user);
  return seen.includes(anchor) || seen.length < CLOUD_SENTENCE_VISITS;
}

/** Counts the visit since `anchor` as one the Radar Cloud sentence showed on. */
export function noteCloudSentence(user: string, anchor: number) {
  const seen = cloudVisits(user);
  if (seen.includes(anchor) || seen.length >= CLOUD_SENTENCE_VISITS) return;
  setRaw(CLOUD_PREFIX + user, JSON.stringify([...seen, anchor]));
}

// "Don't show again" belongs to the person, on every cluster.
export function sinceRowTurnedOff(user: string): boolean {
  return getRaw(OFF_PREFIX + user) === "1";
}

export function turnSinceRowOff(user: string) {
  setRaw(OFF_PREFIX + user, "1");
  emit();
}

/** Test seam: forget the in-memory fallback and cached parses. */
export function resetVisitMemory() {
  memory.clear();
  parsed.clear();
  pruned = false;
}

function subscribe(listener: () => void) {
  listeners.add(listener);
  const onStorage = (e: StorageEvent) => {
    if (e.key?.startsWith(RECORD_PREFIX) || e.key?.startsWith(OFF_PREFIX)) listener();
  };
  window.addEventListener("storage", onStorage);
  return () => {
    listeners.delete(listener);
    window.removeEventListener("storage", onStorage);
  };
}

// ---- Hooks ------------------------------------------------------------------

interface VisitIdentity {
  /** This browser's key for the cluster, person and Radar version; null until all are known. */
  key: string | null;
  user: string;
}

function useVisitIdentity(): VisitIdentity {
  const context = useClusterInfo().data?.context;
  const auth = useAuthMe();
  const version = useRadarVersion();
  const user = auth.data?.username ?? "";
  // Without a version an upgrade can't be told apart, and without the identity
  // (still loading, or /auth/me failed) users can't be told apart: either way
  // nothing is compared.
  const key = !context || !auth.data || !version ? null : JSON.stringify([getApiBase(), context, user, version]);
  return { key, user };
}

/** Keeps the visit going while the Issues list is on screen. */
let pruned = false;

export function useTrackVisit(key: string | null) {
  useEffect(() => {
    if (!key) return;
    if (!pruned) {
      pruned = true;
      pruneVisitRecords(Date.now());
    }
    const tick = () => {
      if (document.visibilityState === "visible") updateVisit(key, (r) => advanceVisit(r, Date.now()));
    };
    const onVisibility = () => {
      // Hiding counts as the last moment on screen; coming back may start a visit.
      if (document.visibilityState === "hidden") updateVisit(key, (r) => advanceVisit(r, Date.now()));
      else tick();
    };
    tick();
    const id = window.setInterval(tick, HEARTBEAT_MS);
    document.addEventListener("visibilitychange", onVisibility);
    window.addEventListener("pagehide", onVisibility);
    return () => {
      window.clearInterval(id);
      document.removeEventListener("visibilitychange", onVisibility);
      window.removeEventListener("pagehide", onVisibility);
    };
  }, [key]);
}

export interface SinceLastVisit extends VisitIdentity {
  record: VisitRecord | undefined;
  turnedOff: boolean;
  /** The time the record is read at; moves with the heartbeat. */
  now: number;
}

function useNow(): number {
  const [now, setNow] = useState(() => Date.now());
  useEffect(() => {
    const tick = () => setNow(Date.now());
    const id = window.setInterval(tick, HEARTBEAT_MS);
    document.addEventListener("visibilitychange", tick);
    return () => {
      window.clearInterval(id);
      document.removeEventListener("visibilitychange", tick);
    };
  }, []);
  return now;
}

export function useSinceLastVisit(): SinceLastVisit {
  const identity = useVisitIdentity();
  const { key, user } = identity;
  const getRecord = () => (key ? readVisit(key) : undefined);
  const stored = useSyncExternalStore(subscribe, getRecord, getRecord);
  const getOff = () => sinceRowTurnedOff(user);
  const turnedOff = useSyncExternalStore(subscribe, getOff, getOff);
  const now = useNow();
  // Read as of now: after a gap the stored record still describes the last
  // visit until the tracker's next write, and a page's effects run first.
  const record = useMemo(() => (stored ? advanceVisit(stored, now) : undefined), [stored, now]);
  return { ...identity, record, turnedOff, now };
}

/** Whether the row's Radar Cloud sentence is on screen, so no other Cloud line shows on the Issues page. */
export function sinceRowShowsCloudLine(state: { rowVisible: boolean; cloudEnabled: boolean }): boolean {
  return state.rowVisible && state.cloudEnabled;
}
