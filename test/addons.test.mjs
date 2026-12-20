import assert from "node:assert/strict";
import { test } from "node:test";
import { chmodSync, cpSync, existsSync, mkdirSync, mkdtempSync, readdirSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, resolve } from "node:path";
import { spawnSync } from "node:child_process";
import { fileURLToPath } from "node:url";

const repo = resolve(dirname(fileURLToPath(import.meta.url)), "..");
const installer = join(repo, "addons", "changelog", "install.mjs");
// A repository made from the template may delete addons/.
const skip = existsSync(installer) ? false : "this repository has no changelog add-on";
// Placeholder SHA for synthetic fixtures (core ADR-0088), not a live pin.
const sha = "0123456789abcdef0123456789abcdef01234567";

function fixture(t) {
  const root = mkdtempSync(join(tmpdir(), "agentic-template-addon-"));
  t.after(() => rmSync(root, { recursive: true, force: true }));
  mkdirSync(join(root, ".github", "workflows"), { recursive: true });
  cpSync(join(repo, "Makefile"), join(root, "Makefile"));
  writeFileSync(join(root, ".github", "workflows", "ci.yml"), [
    "jobs:",
    "  verify:",
    "    steps:",
    `      - uses: actions/checkout@${sha} # v9.0.0`,
    `      - uses: jdx/mise-action@${sha} # v9.0.0`,
    "",
  ].join("\n"), "utf8");
  return root;
}

function run(root, command, args) {
  const env = { ...process.env };
  // Without this, a nested `node --test` reports to the outer run and exits 0.
  delete env.NODE_TEST_CONTEXT;
  delete env.MAKEFLAGS;
  return spawnSync(command, args, { cwd: root, env, encoding: "utf8" });
}

const install = (root) => run(root, process.execPath, [installer, "--root", root]);

test("the changelog add-on installs, takes the CI pins and passes its own tests", { skip }, (t) => {
  const root = fixture(t);
  const installed = install(root);
  assert.equal(installed.status, 0, installed.stderr);

  const workflow = readFileSync(join(root, ".github", "workflows", "changelog.yml"), "utf8");
  const pins = [...workflow.matchAll(/uses: \S+@([0-9a-f]{40}) # (\S+)/g)];
  assert.equal(pins.length, 2);
  for (const [, pinned, version] of pins) assert.deepEqual([pinned, version], [sha, "v9.0.0"]);

  const dryRun = run(root, "make", ["-n", "ci", "BASE=HEAD"]);
  assert.equal(dryRun.status, 0, dryRun.stderr);
  assert.match(dryRun.stdout, /scripts\/changelog\.mjs check/);

  const tests = run(root, process.execPath, ["--test", "test/changelog.test.mjs"]);
  assert.equal(tests.status, 0, tests.stdout);
});

test("the changelog add-on never overwrites a file", { skip }, (t) => {
  const root = fixture(t);
  writeFileSync(join(root, "changelog.mk"), "mine\n", "utf8");
  const result = install(root);
  assert.equal(result.status, 1);
  assert.match(result.stderr, /already present: changelog\.mk/);
  assert.equal(readFileSync(join(root, "changelog.mk"), "utf8"), "mine\n");
  assert.equal(existsSync(join(root, "scripts", "changelog.mjs")), false);
});

test("the changelog add-on ignores uses: text inside a run script", { skip }, (t) => {
  const root = fixture(t);
  const other = "fedcba9876543210fedcba9876543210fedcba98";
  const ci = join(root, ".github", "workflows", "ci.yml");
  writeFileSync(ci, `${readFileSync(ci, "utf8")}${[
    "      - run: |",
    "          cat <<'EXAMPLE'",
    `          - uses: actions/checkout@${other} # v1.0.0`,
    "",
    "          EXAMPLE",
    "      - name: folded",
    "        run: >- # joined into 1 line",
    `          uses: jdx/mise-action@${other} # v1.0.0`,
    "",
  ].join("\n")}`, "utf8");

  const installed = install(root);
  assert.equal(installed.status, 0, installed.stderr);

  const workflow = readFileSync(join(root, ".github", "workflows", "changelog.yml"), "utf8");
  assert.equal(workflow.includes(other), false);
  assert.equal(workflow.split(sha).length - 1, 2);
});

// Every path below the fixture, to show that a refused install changed nothing.
const tree = (root) => readdirSync(root, { recursive: true }).sort();

test("the changelog add-on takes quoted pins from any workflow", { skip }, (t) => {
  const root = fixture(t);
  writeFileSync(join(root, ".github", "workflows", "ci.yml"), "jobs: {}\n", "utf8");
  writeFileSync(join(root, ".github", "workflows", "other.yaml"), [
    "jobs:",
    "  build:",
    "    steps:",
    `      - uses: "actions/checkout@${sha}" # v9.0.0`,
    `      - 'uses': 'jdx/mise-action@${sha}' # v9.0.0`,
    "",
  ].join("\r\n"), "utf8");

  const installed = install(root);
  assert.equal(installed.status, 0, installed.stderr);

  const workflow = readFileSync(join(root, ".github", "workflows", "changelog.yml"), "utf8");
  assert.deepEqual(
    [...workflow.matchAll(/uses: (\S+)@([0-9a-f]{40}) # (\S+)/g)].map((match) => match.slice(1)),
    [["actions/checkout", sha, "v9.0.0"], ["jdx/mise-action", sha, "v9.0.0"]],
  );
});

test("the changelog add-on installs nothing when a file blocks a directory", { skip }, (t) => {
  const root = fixture(t);
  writeFileSync(join(root, "changelog.d"), "mine\n", "utf8");
  const before = tree(root);

  const refused = install(root);
  assert.equal(refused.status, 1);
  assert.match(refused.stderr, /changelog\.d is not a directory; nothing changed/);
  assert.deepEqual(tree(root), before);

  rmSync(join(root, "changelog.d"));
  const retried = install(root);
  assert.equal(retried.status, 0, retried.stderr);
});

// Root ignores file modes, so the failure cannot be provoked there.
const skipModes = skip || (process.getuid?.() === 0 ? "file modes do not stop root" : false);

test("the changelog add-on removes its files when a write fails", { skip: skipModes }, (t) => {
  const root = fixture(t);
  const locked = join(root, "test");
  mkdirSync(locked);
  chmodSync(locked, 0o500);
  t.after(() => existsSync(locked) && chmodSync(locked, 0o700));
  const before = tree(root);

  const failed = install(root);
  assert.equal(failed.status, 1);
  assert.match(failed.stderr, /nothing changed/);
  assert.deepEqual(tree(root), before);
});
