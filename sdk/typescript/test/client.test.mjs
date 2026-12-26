import assert from "node:assert/strict";
import test from "node:test";

test("TypeScript SDK source exports CellBoxClient and SandboxSession", async () => {
  const fs = await import("node:fs");
  const src = fs.readFileSync(new URL("../src/index.ts", import.meta.url), "utf8");
  assert.ok(src.includes("export class CellBoxClient"));
  assert.ok(src.includes("export class SandboxSession"));
  assert.ok(src.includes("fork("));
  assert.ok(src.includes("runEval("));
  assert.ok(src.includes("clusterSummary("));
  assert.ok(src.includes("createApiKey("));
  assert.ok(src.includes("usage("));
});
