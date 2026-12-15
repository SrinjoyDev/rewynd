// What the dashboard hands a coding agent for one request (REQ-053, Journey C; prototype component
// agent-menu): the short id, the full id, the three CLI commands, the dashboard link and the agent
// prompt, each runnable or pasteable as copied.
//
// The short id is the server's short_id: the shortest prefix of at least 8 characters that no other
// recorded id shared when the server answered. A request recorded since can share it, so before any
// text is built the short id is lengthened, two hex characters at a time, against the ids the page
// holds, until none of them shares it (REQ-053 criterion 4, the prototype's shortId). It is never
// shortened: the server's answer already covers the ids the page does not hold. Pure: agentText.test.ts
// drives it with plain objects.

import type { ModelRequest } from "../api/types.ts";
import { isJob, statusText } from "./format.ts";

/** The parts of a list row or a detail the texts read. */
export type AgentItem = { short_id: string; request: Pick<ModelRequest, "id"> };

export type AgentTexts = {
  /** The short id, lengthened until no held id shares it. */
  short: string;
  /** The 32-character trace id. */
  full: string;
  show: string;
  diagnose: string;
  export: string;
  /** The request's dashboard page, the same link MCP returns as dashboard_url. */
  link: string;
  prompt: string;
};

/**
 * summary names a request for the agent: "POST /api/orders → 500", or for a job "JOB process
 * email.send → fail".
 */
export function summary(r: ModelRequest): string {
  return `${isJob(r) ? "JOB " : ""}${r.method} ${r.path} → ${statusText(r)}`;
}

/**
 * uniqueShort lengthens short, two characters of full at a time, until no id in ids other than full
 * starts with it, or it is the whole id. A short id that is not a prefix of full is replaced by
 * full's prefix of the same length.
 */
export function uniqueShort(short: string, full: string, ids: Iterable<string>): string {
  const others: string[] = [];
  for (const id of ids) if (id !== full) others.push(id);
  let s = full.startsWith(short) ? short : full.slice(0, short.length);
  while (s.length < full.length && others.some((id) => id.startsWith(s))) s = full.slice(0, Math.min(full.length, s.length + 2));
  return s;
}

/** dashboardBase is the core's dashboard address as it reported it (meta ui_url), always ending in "/". */
export function dashboardBase(uiURL: string): string {
  return uiURL.endsWith("/") ? uiURL : `${uiURL}/`;
}

/**
 * texts builds everything the agent menu copies for item: sum is its summary(), address the core's
 * ui_url (http://127.0.0.1:4319/), and ids the request ids the page holds.
 */
export function texts(item: AgentItem, sum: string, address: string, ids: Iterable<string>): AgentTexts {
  const full = item.request.id;
  const s = uniqueShort(item.short_id, full, ids);
  return {
    short: s,
    full,
    show: `rewynd show ${s} --json`,
    diagnose: `rewynd diagnose ${s} --json`,
    export: `rewynd export ${s} -o rewynd-${s}.html`,
    link: `${dashboardBase(address)}requests/${s}`,
    prompt: `Use rewynd to debug request ${s} (${sum}). Call the rewynd MCP tool diagnose with id "${s}", then get_request for the full trace.`,
  };
}

/** The toast's preview of a copied prompt: its first 64 characters, then "…". */
export const PREVIEW_CHARS = 64;

/** promptPreview is what the toast says after Copy for agent: "For your agent: <first 64 characters>…". */
export function promptPreview(prompt: string): string {
  const chars = Array.from(prompt);
  return `For your agent: ${chars.slice(0, PREVIEW_CHARS).join("")}${chars.length > PREVIEW_CHARS ? "…" : ""}`;
}
