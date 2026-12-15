// Delete a baseline (prototype actions load-delete-baseline and load-delete-confirm, overlay
// ov-delete; REQ-038, NFR-004, NFR-014): an alertdialog naming the file it removes. Delete sends
// DELETE /api/v1/baselines/{name} with the token; done (or already gone) closes it with a toast,
// the baseline leaves the list and a comparison with it ends. A failure keeps the baseline and says
// why, in the dialog. Cancel or Esc closes it, and focus returns to where it was.

import { useLayoutEffect, useRef, useState } from "preact/hooks";
import { show } from "../../components/Toast.tsx";
import { deleteBaseline } from "../../state/load.ts";

/** deletedToast is what a delete says when it is done. */
export const deletedToast = (name: string): string => `Deleted baseline ‘${name}’`;

/** DeleteDialog asks to delete name while it is not null, and calls onClose(deleted) when it closes. */
export function DeleteDialog({ name, onClose }: { name: string | null; onClose: (deleted: boolean) => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const deleted = useRef(false);
  const [error, setError] = useState("");
  const [pending, setPending] = useState(false);

  useLayoutEffect(() => {
    const d = dialog.current;
    if (name === null || !d || d.open) return;
    deleted.current = false;
    setError("");
    d.showModal(); // focus goes to Cancel, the first control
  }, [name]);

  const confirm = async () => {
    if (name === null || pending) return;
    setPending(true);
    const r = await deleteBaseline(name);
    setPending(false);
    if (!r.ok) return setError(r.reason);
    deleted.current = true;
    show(deletedToast(name));
    dialog.current?.close();
  };

  return (
    <dialog
      ref={dialog}
      class="dlg"
      role="alertdialog"
      aria-labelledby="ov-delete-h"
      aria-describedby="ov-delete-note"
      data-testid="ov-delete"
      onClose={() => onClose(deleted.current)}
    >
      <div class="dlg-head">
        <h2 id="ov-delete-h">Delete baseline ‘{name}’?</h2>
      </div>
      <p class="dlg-note" id="ov-delete-note">
        Removes <span class="mono">snapshots/{name}.json</span>. <code class="mono">rewynd stats --baseline</code> will no longer find it. Recorded requests are not
        affected.
      </p>
      <p class="fld-err" role="alert" data-testid="delete-err">
        {error}
      </p>
      <div class="dlg-actions">
        <button type="button" class="btn" onClick={() => dialog.current?.close()}>
          Cancel
        </button>
        <button type="button" class="btn btn-danger" data-testid="delete-confirm" disabled={pending} onClick={confirm}>
          {pending ? "Deleting…" : "Delete"}
        </button>
      </div>
    </dialog>
  );
}
