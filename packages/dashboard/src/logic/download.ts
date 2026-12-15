// Saving bytes the core sent as a file on the developer's machine (REQ-051: Download HTML). The page
// never rebuilds what it saves: it hands the browser the exact bytes the API answered, as an opaque
// application/octet-stream, under the name given, through a hidden anchor with the download
// attribute that points at a blob: URL minted here from those bytes. The URL is revoked as soon as the
// click has started the download, so the bytes do not stay reachable from the page.
//
// This is the one file in src/ allowed to point an anchor at a URL (scripts/check-sinks.mjs), and
// only at a blob: URL made from the page's own bytes, once: recorded text never becomes a link
// (NFR-005, threat T5).

/** saveFile downloads bytes as a file called name. */
export function saveFile(bytes: Blob | ArrayBuffer, name: string): void {
  const blob = new Blob([bytes], { type: "application/octet-stream" });
  const a = document.createElement("a");
  a.download = name;
  a.hidden = true;
  a.href = URL.createObjectURL(blob);
  const url = a.href;
  document.body.append(a);
  try {
    a.click();
  } finally {
    a.remove();
    URL.revokeObjectURL(url);
  }
}
