// The shared contract test (Technical Design §6.3): the TypeScript decoders read the golden
// responses the Go handler tests write to core/internal/ui/testdata (AC-8). Each golden must decode,
// and decoding must give back exactly the golden: a field the Go side renamed or added that the
// TypeScript mirror does not know fails here, and a field the mirror renamed fails to decode.

import assert from "node:assert/strict";
import { readdirSync, readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { describe, test } from "node:test";
import { fileURLToPath } from "node:url";
import {
  DecodeError,
  decodeBaselineInfo,
  decodeBaselines,
  decodeClearResult,
  decodeCompareResponse,
  decodeHead,
  decodeMeta,
  decodeProblem,
  decodeRequestDetail,
  decodeRequestPage,
  decodeSavedBaseline,
  decodeServices,
  decodeStatsResponse,
  PROBLEM_TYPE_PREFIX,
  type Decoder,
} from "../../src/api/types.ts";

const testdata = resolve(fileURLToPath(import.meta.url), "../../../../../core/internal/ui/testdata");

const goldens = readdirSync(testdata)
  .filter((f) => f.endsWith(".json"))
  .sort()
  .map((name) => ({ name, value: JSON.parse(readFileSync(join(testdata, name), "utf8")) as unknown }));

// The decoder for a golden: a Problem by its type, otherwise by the name of the response it holds.
const byName: [RegExp, Decoder<unknown>][] = [
  [/^meta\b/, decodeMeta],
  [/^head\b/, decodeHead],
  [/^(requests|request-page|page)\b/, decodeRequestPage],
  [/^(request|request-detail|detail)\b/, decodeRequestDetail],
  [/^services\b/, decodeServices],
  [/^(stats|load)\b/, decodeStatsResponse],
  [/^(baseline-)?compare\b/, decodeCompareResponse],
  [/^baseline-info\b/, decodeBaselineInfo],
  [/^baselines\b/, decodeBaselines],
  [/^baseline-saved\b/, decodeSavedBaseline],
  [/^clear\b/, decodeClearResult],
];

function decoderFor(name: string, value: unknown): Decoder<unknown> | undefined {
  const type = (value as { type?: unknown } | null)?.type;
  if (typeof type === "string" && type.startsWith(PROBLEM_TYPE_PREFIX)) return decodeProblem;
  return byName.find(([re]) => re.test(name))?.[1];
}

const golden = (name: string) => {
  const g = goldens.find((x) => x.name === name);
  assert.ok(g, `core/internal/ui/testdata/${name} is missing`);
  return structuredClone(g.value) as Record<string, unknown>;
};

describe("the Go handler goldens", () => {
  test("the goldens this card's types depend on are there", () => {
    for (const name of ["meta.json", "head.json", "head-empty.json", "forbidden.json", "store-unavailable.json"]) golden(name);
  });

  for (const { name, value } of goldens) {
    const decode = decoderFor(name, value);
    if (!decode) {
      test(`${name} decodes`, { todo: "no TypeScript decoder names this golden yet; the card that adds its view adds one" }, () => {});
      continue;
    }
    test(`${name} decodes to exactly the golden`, () => {
      assert.deepStrictEqual(decode(value), value);
    });
  }
});

describe("the decoders catch a contract change", () => {
  test("a renamed field fails to decode, naming the field", () => {
    const meta = golden("meta.json");
    meta.database_path = meta.db_path;
    delete meta.db_path;
    assert.throws(() => decodeMeta(meta), (err: unknown) => err instanceof DecodeError && err.at === "meta.db_path");
  });

  test("a field of the wrong type fails to decode", () => {
    const head = golden("head.json");
    head.count = "2";
    assert.throws(() => decodeHead(head), (err: unknown) => err instanceof DecodeError && err.at === "head.count");
    const meta = golden("meta.json");
    (meta.otlp as Record<string, unknown>).grpc = 4317;
    assert.throws(() => decodeMeta(meta), (err: unknown) => err instanceof DecodeError && err.at === "meta.otlp.grpc");
  });

  test("a field the TypeScript mirror does not know makes the golden differ from its decoding", () => {
    const head = golden("head.json");
    head.newest_recorded_at = 1761600001000000000;
    assert.notDeepStrictEqual(decodeHead(head), head);
  });

  test("another api_version or product is refused", () => {
    assert.throws(() => decodeHead({ ...golden("head.json"), api_version: 2 }), DecodeError);
    assert.throws(() => decodeMeta({ ...golden("meta.json"), product: "other" }), DecodeError);
  });

  test("gRPC disabled is null, and an empty buffer has null bounds", () => {
    const meta = golden("meta.json");
    (meta.otlp as Record<string, unknown>).grpc = null;
    assert.equal(decodeMeta(meta).otlp.grpc, null);
    const empty = decodeHead(golden("head-empty.json"));
    assert.equal(empty.count, 0);
    assert.equal(empty.oldest_started_at, null);
    assert.equal(empty.newest_started_at, null);
  });

  test("the services list decodes by name and count, and a count must be a whole number", () => {
    const services = golden("services.json");
    assert.deepEqual(decodeServices(services).services.map((s) => s.name), ["api", "billing", "gateway", "worker"]);
    (services.services as Record<string, unknown>[])[0]!.requests = "1";
    assert.throws(() => decodeServices(services), (err: unknown) => err instanceof DecodeError && err.at === "services.services[0].requests");
  });

  test("REWYND-021: a detail's problems are null when there are none, as rewynd diagnose --json prints them, and decode to []", () => {
    const detail = golden("request.json");
    assert.ok(Array.isArray(detail.problems) && detail.problems.length > 0, "the golden carries problems");
    assert.deepEqual(decodeRequestDetail({ ...detail, problems: null }).problems, []);
    assert.throws(() => decodeRequestDetail({ ...detail, problems: "none" }), (err: unknown) => err instanceof DecodeError && err.at === "detail.problems");
    assert.throws(() => decodeRequestDetail({ ...detail, problems: [{ summary: "x" }] }), (err: unknown) => err instanceof DecodeError && err.at === "detail.problems[0].type");
  });

  test("a Problem's type must be a rewynd problem", () => {
    assert.throws(() => decodeProblem({ ...golden("forbidden.json"), type: "about:blank" }), DecodeError);
  });
});
