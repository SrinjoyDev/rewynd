// Save baseline… (prototype actions load-save-baseline, load-save-submit and load-replace-confirm,
// overlays ov-save and ov-replace; REQ-036, NFR-004, NFR-009, NFR-014, threat T9): the load view's
// primary action, its modal dialog with the name field focused, and the confirmation that replaces
// a baseline of the same name.
//
// The name is checked as the server checks it before anything is sent, and a refusal is said
// inline, linked to the field (aria-describedby, role=alert), which keeps focus; the server stays the
// authority, and its own refusal is said the same way. A taken name (409) closes the dialog and asks
// "Replace baseline ‘<name>’?" (an alertdialog): Keep it goes back to the dialog with the name kept,
// Replace sends the save again with replace. Esc closes either, and focus returns to Save baseline….

import { useRef, useState } from "preact/hooks";
import { XIcon } from "../../components/XIcon.tsx";
import { show } from "../../components/Toast.tsx";
import { nameRefusal, NOTHING_WRITTEN, savedAt, scopeWords, since, snapshotFile } from "../../logic/baselines.ts";
import { coreBlocked } from "../../state/connection.ts";
import { baselines, nothingRecorded, saveBaseline, scope } from "../../state/load.ts";

const NAME_ID = "save-name";

/** savedToast is what a save says when it is done. */
export const savedToast = (name: string): string => `Saved baseline ‘${name}’ — snapshots/${name}.json`;

export function SaveBaseline() {
  const save = useRef<HTMLDialogElement>(null);
  const replace = useRef<HTMLDialogElement>(null);
  const field = useRef<HTMLInputElement>(null);
  const opener = useRef<HTMLElement | null>(null);
  // Whether the dialog the developer is in is still open: an answer that comes after they left it opens nothing.
  const live = useRef(false);
  const [name, setName] = useState("");
  const [error, setError] = useState("");
  const [replaceError, setReplaceError] = useState("");
  const [pending, setPending] = useState(false);
  const empty = nothingRecorded.value;
  // Saving needs the core: while it does not answer, the control says why it is off (REQ-071 criterion 1).
  const blocked = coreBlocked.value;

  const openSave = (keep: boolean) => {
    if (!keep) {
      setName("");
      setError("");
    }
    live.current = true;
    save.current?.showModal();
    field.current?.focus();
  };
  // Focus goes back to Save baseline… once neither dialog is open (also after Esc).
  const onClosed = () => {
    if (save.current?.open || replace.current?.open) return;
    live.current = false;
    if (opener.current?.isConnected) opener.current.focus();
  };
  const refuse = (why: string) => {
    setError(why);
    field.current?.focus();
  };
  const done = (saved: string) => {
    live.current = false;
    save.current?.close();
    replace.current?.close();
    show(savedToast(saved));
  };

  const submit = async (e: Event) => {
    e.preventDefault(); // method=dialog would close the dialog before the name is checked
    if (pending) return;
    const typed = name;
    const why = nameRefusal(typed);
    if (why !== null) return refuse(`${why}${NOTHING_WRITTEN}`);
    setPending(true);
    const r = await saveBaseline(typed, false);
    setPending(false);
    if (r.ok) return done(typed);
    if (!live.current) {
      if (!r.conflict) show(`Baseline ‘${typed}’ was not saved: ${r.reason}`, { error: true });
      return;
    }
    if (!r.conflict) return refuse(r.reason);
    // The name is taken: ask before replacing it.
    setReplaceError("");
    save.current?.close();
    replace.current?.showModal();
  };

  const confirmReplace = async () => {
    if (pending) return;
    setPending(true);
    const r = await saveBaseline(name, true);
    setPending(false);
    if (r.ok) return done(name);
    const reason = r.conflict ? "The baseline exists and was not replaced." : r.reason;
    if (live.current) setReplaceError(reason);
    else show(`Baseline ‘${name}’ was not replaced: ${reason}`, { error: true });
  };

  const keepIt = () => {
    replace.current?.close();
    openSave(true);
  };

  const listed = baselines.value?.find((b) => b.name === name);
  const at = listed ? savedAt(listed) : null;

  return (
    <>
      <button
        type="button"
        class="btn btn-primary"
        data-testid="load-save-baseline"
        disabled={empty || blocked !== ""}
        title={blocked || (empty ? "Nothing is recorded yet: there are no figures to save." : undefined)}
        onClick={(e) => {
          opener.current = e.currentTarget;
          openSave(false);
        }}
      >
        Save baseline…
      </button>

      <dialog ref={save} class="dlg" aria-labelledby="ov-save-h" data-testid="ov-save" onClose={onClosed}>
        <form method="dialog" noValidate onSubmit={submit}>
          <div class="dlg-head">
            <h2 id="ov-save-h">Save baseline</h2>
            <button type="button" class="icon-btn" aria-label="Close" onClick={() => save.current?.close()}>
              <XIcon />
            </button>
          </div>
          <p class="dlg-note">
            Saves the current figures and their scope (<span data-testid="save-scope">{scopeWords(scope.value)}</span>) so you can compare after a change — here
            or with <code class="mono">rewynd stats --baseline</code>.
          </p>
          <label class="fld-l" for={NAME_ID}>
            Name
          </label>
          <input
            ref={field}
            id={NAME_ID}
            class="fld mono"
            type="text"
            maxLength={80}
            autocomplete="off"
            spellcheck={false}
            placeholder="before"
            aria-describedby="save-hint save-err"
            aria-invalid={error ? "true" : undefined}
            data-testid="save-name"
            value={name}
            onInput={(e) => {
              const v = e.currentTarget.value;
              setName(v);
              // Once a refusal is shown, it follows the name until the name is one the dashboard saves.
              if (error) {
                const why = nameRefusal(v);
                setError(why === null ? "" : `${why}${NOTHING_WRITTEN}`);
              }
            }}
          />
          <p class="fld-hint" id="save-hint">
            Letters, digits, <span class="mono">. _ -</span>; starts with a letter or digit; up to 64 characters. Saved as{" "}
            <span class="mono" data-testid="save-path">
              {snapshotFile(name)}
            </span>
            .
          </p>
          <p class="fld-err" id="save-err" role="alert" data-testid="save-err">
            {error}
          </p>
          <div class="dlg-actions">
            <button type="button" class="btn" onClick={() => save.current?.close()}>
              Cancel
            </button>
            <button type="submit" class="btn btn-primary" data-testid="save-submit" disabled={pending}>
              {pending ? "Saving…" : "Save"}
            </button>
          </div>
        </form>
      </dialog>

      <dialog ref={replace} class="dlg" role="alertdialog" aria-labelledby="ov-replace-h" aria-describedby="ov-replace-note" data-testid="ov-replace" onClose={onClosed}>
        <div class="dlg-head">
          <h2 id="ov-replace-h">
            Replace baseline ‘<span class="mono">{name}</span>’?
          </h2>
        </div>
        <p class="dlg-note" id="ov-replace-note">
          {at === null ? "It already exists." : `It was saved ${since(Date.now() - at, true)}.`} Its figures will be overwritten with the current ones; the CLI reads the
          new file from now on.
        </p>
        <p class="fld-err" role="alert" data-testid="replace-err">
          {replaceError}
        </p>
        <div class="dlg-actions">
          <button type="button" class="btn" data-testid="replace-keep" onClick={keepIt}>
            Keep it
          </button>
          <button type="button" class="btn btn-primary" data-testid="replace-confirm" disabled={pending} onClick={confirmReplace}>
            {pending ? "Replacing…" : "Replace"}
          </button>
        </div>
      </dialog>
    </>
  );
}
