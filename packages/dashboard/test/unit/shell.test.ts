// What the top bar and status bar derive from meta (AC-2): the host the core serves the dashboard
// on, the OTLP listeners, and which view a path belongs to; and the keyboard overlay, which lists
// every shortcut from the one registry (REWYND-019 AC-7).

import assert from "node:assert/strict";
import { test } from "node:test";
import { SHORTCUTS } from "../../src/logic/shortcuts.ts";
import { helpRows } from "../../src/views/Help.tsx";
import { connLabels, hostOf, keyViewOf, viewOf } from "../../src/views/Shell.tsx";
import { grpcLabel } from "../../src/views/StatusBar.tsx";

test("the brand shows the host and port of the core's ui_url", () => {
  assert.equal(hostOf("http://127.0.0.1:4319/"), "127.0.0.1:4319");
  assert.equal(hostOf("http://127.0.0.1:5999/"), "127.0.0.1:5999");
  assert.equal(hostOf("http://[::1]:4319/"), "[::1]:4319");
});

test("gRPC reads as its port beside OTLP/HTTP on the same host, its address elsewhere, and off when disabled", () => {
  assert.equal(grpcLabel("127.0.0.1:4318", "127.0.0.1:4317"), ":4317");
  assert.equal(grpcLabel("127.0.0.1:4318", "127.0.0.2:4317"), "127.0.0.2:4317");
  assert.equal(grpcLabel("[::1]:4318", "[::1]:4317"), ":4317");
  assert.equal(grpcLabel("127.0.0.1:4318", null), "off");
});

test("/ and /requests/:id are the Requests view; /load is Load", () => {
  assert.equal(viewOf("/"), "requests");
  assert.equal(viewOf("/requests/6928a80f"), "requests");
  assert.equal(viewOf("/load"), "load");
});

test("AC-4: the connection tag reads PAUSED while live is paused, as a word in the paused colour", () => {
  assert.deepEqual(connLabels.paused, { text: "PAUSED", cls: "conn conn-paused" });
  assert.equal(connLabels.live.text, "LIVE");
});

test("REWYND-019 AC-7, REWYND-022 AC-8, REWYND-023 AC-4: the ? overlay lists every shortcut once, from the registry, in the prototype's order, o, a and Shift C included", () => {
  assert.deepEqual(
    helpRows().map((r) => [r.keys, r.description]),
    [
      ["j ↓ / k ↑", "Move the selection"],
      ["g / G", "First / last row"],
      ["Enter", "Open the selected request"],
      ["Esc", "Close the detail · clear and leave search"],
      ["j / k", "Step through requests"],
      ["/", "Search by path or id"],
      ["e", "Jump to the next error"],
      ["f", "Cycle status class (all → 5xx → 4xx → 2xx)"],
      ["s", "Toggle slow (≥ threshold, default 500 ms)"],
      ["p", "Pause / resume live"],
      ["a", "Copy the selected request for your agent"],
      ["o", "Jump to the next outbound call (failed first)"],
      ["Shift S", "Load view"],
      ["Shift C", "Clear all (every service)"],
      ["?", "This overlay"],
    ],
  );
  assert.deepEqual(
    helpRows().map((r) => r.id),
    SHORTCUTS.map((s) => s.id),
  );
});

test("REWYND-019 AC-7: keys work in the view they are pressed in: the list at /, a detail at /requests/:id, neither elsewhere", () => {
  assert.equal(keyViewOf("/"), "list");
  assert.equal(keyViewOf("/requests/6928a80f"), "detail");
  assert.equal(keyViewOf("/load"), "other");
  assert.equal(keyViewOf("/nowhere"), "other");
});
