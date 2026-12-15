// The dashboard's keyboard (REQ-015, NFR-014; the design language's keyboard map, the TUI's keys
// where they exist): the one registry of shortcuts. Each shortcut is defined here once, with its
// keys, how the Help overlay shows them, what it does and where it works (the list, the detail, or
// any view), and the view that owns its behaviour binds the handler while it is on screen. Help
// renders this table, in the prototype's order, so every key is listed once, and a key is defined
// here only once its behaviour exists. a works in the list and in a detail (the Requests view): the
// list binds it to the selected row's agent menu, a detail to its Copy for agent.
//
// No shortcut fires while focus is in a text field (an input, textarea, select or contenteditable
// element), while a dialog is open, or with Ctrl, Meta or Alt held. Pure: shortcuts.test.ts drives
// it with plain objects for events.

/** Where a shortcut works: the list, a detail, both (the Requests view), or any view. */
export type Scope = "list" | "detail" | "requests" | "any";
export type View = "list" | "detail" | "other";

export type ShortcutId = "move" | "ends" | "open" | "close" | "step" | "outbound" | "search" | "next-error" | "status" | "slow" | "pause" | "agent" | "load" | "clear" | "help";

export type Shortcut = {
  id: ShortcutId;
  /** The KeyboardEvent.key values that trigger it. */
  keys: readonly string[];
  /** Only with Shift held: Shift S is the load view, s alone toggles Slow; Shift C clears the buffer. */
  shift?: boolean;
  /** How Help shows the keys: alternatives, each a sequence of key caps ("j ↓ / k ↑", "Shift S"). */
  caps: readonly (readonly string[])[];
  description: string;
  scope: Scope;
};

/** Every shortcut, in the order Help lists them. */
export const SHORTCUTS: readonly Shortcut[] = [
  { id: "move", keys: ["j", "ArrowDown", "k", "ArrowUp"], caps: [["j", "↓"], ["k", "↑"]], description: "Move the selection", scope: "list" },
  { id: "ends", keys: ["g", "G"], caps: [["g"], ["G"]], description: "First / last row", scope: "list" },
  { id: "open", keys: ["Enter"], caps: [["Enter"]], description: "Open the selected request", scope: "list" },
  { id: "close", keys: ["Escape"], caps: [["Esc"]], description: "Close the detail · clear and leave search", scope: "detail" },
  { id: "step", keys: ["j", "k"], caps: [["j"], ["k"]], description: "Step through requests", scope: "detail" },
  { id: "search", keys: ["/"], caps: [["/"]], description: "Search by path or id", scope: "list" },
  { id: "next-error", keys: ["e"], caps: [["e"]], description: "Jump to the next error", scope: "list" },
  { id: "status", keys: ["f"], caps: [["f"]], description: "Cycle status class (all → 5xx → 4xx → 2xx)", scope: "list" },
  { id: "slow", keys: ["s"], caps: [["s"]], description: "Toggle slow (≥ threshold, default 500 ms)", scope: "list" },
  { id: "pause", keys: ["p"], caps: [["p"]], description: "Pause / resume live", scope: "list" },
  { id: "agent", keys: ["a"], caps: [["a"]], description: "Copy the selected request for your agent", scope: "requests" },
  { id: "outbound", keys: ["o"], caps: [["o"]], description: "Jump to the next outbound call (failed first)", scope: "detail" },
  { id: "load", keys: ["S"], shift: true, caps: [["Shift", "S"]], description: "Load view", scope: "any" },
  { id: "clear", keys: ["C"], shift: true, caps: [["Shift", "C"]], description: "Clear all (every service)", scope: "list" },
  { id: "help", keys: ["?"], caps: [["?"]], description: "This overlay", scope: "any" },
];

/** The parts of a keyboard event a shortcut reads. */
export type KeyLike = {
  key: string;
  shiftKey: boolean;
  ctrlKey: boolean;
  metaKey: boolean;
  altKey: boolean;
  defaultPrevented: boolean;
  target: unknown;
};

/** A handler acts on its key, and returns false when it did not (so the browser's own action stands). */
export type Handler = (e: KeyLike) => boolean | void;

const handlers = new Map<ShortcutId, Handler>();

/** bind gives shortcuts their handlers while a view is on screen, and returns the function that takes them back. */
export function bind(bound: Partial<Record<ShortcutId, Handler>>): () => void {
  const entries = Object.entries(bound) as [ShortcutId, Handler][];
  for (const [id, h] of entries) handlers.set(id, h);
  return () => {
    for (const [id, h] of entries) if (handlers.get(id) === h) handlers.delete(id);
  };
}

/** isTextField reports whether a key typed at target is text: an input, a textarea, a select or contenteditable. */
export function isTextField(target: unknown): boolean {
  if (typeof target !== "object" || target === null) return false;
  const el = target as { tagName?: unknown; isContentEditable?: unknown };
  if (el.isContentEditable === true) return true;
  const tag = typeof el.tagName === "string" ? el.tagName.toUpperCase() : "";
  return tag === "INPUT" || tag === "TEXTAREA" || tag === "SELECT";
}

/** inScope reports whether a shortcut of scope works in view. */
export function inScope(scope: Scope, view: View): boolean {
  return scope === "any" || scope === view || (scope === "requests" && view !== "other");
}

/** shortcutFor is the shortcut a key names in a view, if any. */
export function shortcutFor(e: Pick<KeyLike, "key" | "shiftKey">, view: View): Shortcut | undefined {
  return SHORTCUTS.find((s) => s.keys.includes(e.key) && (!s.shift || e.shiftKey) && inScope(s.scope, view));
}

/**
 * dispatch runs the shortcut a key names in the view, and reports whether it acted, so the caller
 * prevents the browser's own action only then. Nothing fires while a dialog is open, in a text
 * field, with Ctrl, Meta or Alt held, or when another handler already took the key.
 */
export function dispatch(e: KeyLike, ctx: { view: View; dialogOpen: boolean }): boolean {
  if (e.defaultPrevented || e.ctrlKey || e.metaKey || e.altKey || ctx.dialogOpen || isTextField(e.target)) return false;
  const s = shortcutFor(e, ctx.view);
  const h = s && handlers.get(s.id);
  return h ? h(e) !== false : false;
}

/**
 * nextErrorIndex is e's target, the TUI's nextError: the first row after from, wrapping round to
 * from itself, whose isError holds; -1 when none does. With nothing selected (from -1) it starts
 * at the first row.
 */
export function nextErrorIndex(n: number, isError: (i: number) => boolean, from: number): number {
  for (let i = 1; i <= n; i++) {
    const j = (((from + i) % n) + n) % n;
    if (isError(j)) return j;
  }
  return -1;
}
