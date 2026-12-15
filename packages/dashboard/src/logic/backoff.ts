// The retry schedule while the core does not answer (REQ-071 criterion 2, Technical Design §5.9):
// once two polls in a row have failed, the page asks again after 1 s, then 2, 4 and 8 s, then every
// 10 s for as long as the tab is open. Each step is one head request, and no step runs while the tab
// is hidden. Pure: backoff.test.ts drives it with plain numbers, connection.ts schedules from it,
// and the offline banner counts down with retryLabel.

/** The first retry's wait, doubled at each failed retry. */
export const BACKOFF_FIRST_MS = 1000;
/** The longest wait between two retries, kept forever once reached. */
export const BACKOFF_MAX_MS = 10_000;

/** backoffDelay is the wait before a retry while offline: retry 0 waits 1 s, then 2, 4, 8, and 10 s from retry 4 on. */
export function backoffDelay(retry: number): number {
  if (!(retry > 0)) return BACKOFF_FIRST_MS;
  return Math.min(BACKOFF_MAX_MS, BACKOFF_FIRST_MS * 2 ** Math.min(retry, 4));
}

/** A retry the poller has scheduled: when it is due (ms on the poller's clock) and the step's wait. */
export type Retry = { at: number; delay: number };

/**
 * retryLabel is the offline banner's countdown: "Retrying in 4s · backoff 8s", the whole seconds
 * left (at least 1) and the step's wait; "Retrying now…" while a retry is in flight, or due.
 */
export function retryLabel(retry: Retry | null, now: number): string {
  if (retry === null || retry.at <= now) return "Retrying now…";
  return `Retrying in ${Math.ceil((retry.at - now) / 1000)}s · backoff ${Math.round(retry.delay / 1000)}s`;
}
