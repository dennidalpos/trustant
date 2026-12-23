// web/tailwind.css is generated and committed; a class added to a page without
// regenerating it would silently render unstyled.
import assert from "node:assert/strict";
import { execFileSync } from "node:child_process";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { createRequire } from "node:module";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";
import test from "node:test";
import { fileURLToPath } from "node:url";

const root = fileURLToPath(new URL("..", import.meta.url));
const require = createRequire(import.meta.url);

test("web/tailwind.css is up to date (npm run build:css)", (t) => {
  const manifest = require.resolve("@tailwindcss/cli/package.json");
  const cli = join(dirname(manifest), require(manifest).bin.tailwindcss);
  const folder = mkdtempSync(join(tmpdir(), "trustant-css-"));
  t.after(() => rmSync(folder, { recursive: true, force: true }));
  const output = join(folder, "tailwind.css");
  execFileSync(process.execPath, [cli, "-i", "assets/styles/tailwind.input.css", "-o", output, "--minify"], {
    cwd: root,
    stdio: "pipe",
  });
  const normalize = (path) => readFileSync(path, "utf8").replaceAll("\r\n", "\n").trim();
  assert.equal(normalize(join(root, "web", "tailwind.css")), normalize(output));
});
