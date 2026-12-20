#!/usr/bin/env node
// Installs the changelog add-on: copies files/ into the repository and gives
// the copied workflow the action pins that the repository has now. It installs
// every file or none.
//   node addons/changelog/install.mjs [--root DIR]
import {
  constants, copyFileSync, existsSync, lstatSync, mkdirSync, readdirSync, readFileSync, rmSync, statSync, writeFileSync,
} from "node:fs";
import { dirname, join, relative, resolve } from "node:path";
import { fileURLToPath } from "node:url";
import { parseArgs } from "node:util";

const source = join(dirname(fileURLToPath(import.meta.url)), "files");
const { values } = parseArgs({ options: { root: { type: "string", default: "." } } });
const root = resolve(values.root);
const workflow = ".github/workflows/changelog.yml";
// The `uses:` forms that the gate reads: a plain or quoted key and value.
const usesLine = /^([ \t]*(?:-[ \t]+)?(?:uses|"uses"|'uses')[ \t]*:[ \t]+)("[^"]*"|'[^']*'|[^\s#"']+)([ \t]+#.*?)?[ \t]*$/;
const actionPin = /^([^@\s]+)@[0-9a-f]{40}$/;

function readPin(line) {
  const match = usesLine.exec(line);
  if (!match) return null;
  const value = match[2].replace(/^(["'])(.*)\1$/, "$2");
  const action = actionPin.exec(value)?.[1];
  return action ? { key: match[1], action, value, comment: match[3] ?? "" } : null;
}

// The lines that are YAML structure: text under a `key: |` or `key: >` scalar
// is what a step runs, never a pin. Same rule as structureLines() in
// scripts/check-template.mjs.
function structureLines(text) {
  const lines = [];
  let blockIndent = -1;
  for (const line of text.split(/\r?\n/)) {
    const indent = line.length - line.trimStart().length;
    const blank = line.trim() === "";
    if (blockIndent >= 0) {
      if (blank || indent > blockIndent) continue;
      blockIndent = -1;
    }
    lines.push(line);
    if (!blank && /^\s*(?:-\s+)?[\w.-]+:[ \t]+[|>][-+0-9]*[ \t]*(?:#.*)?$/.test(line)) blockIndent = indent;
  }
  return lines;
}

// The files whose pins the gate compares: workflows and composite actions.
function pinFiles(directory, isPinFile) {
  if (!existsSync(directory)) return [];
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const path = join(directory, entry.name);
    if (entry.isDirectory()) return pinFiles(path, isPinFile);
    return entry.isFile() && isPinFile(entry.name) ? [path] : [];
  });
}

function currentPins() {
  const files = [
    ...pinFiles(join(root, ".github", "workflows"), (name) => /\.ya?ml$/.test(name)),
    ...pinFiles(join(root, ".github", "actions"), (name) => /^action\.ya?ml$/.test(name)),
  ];
  const lines = files.flatMap((file) => structureLines(readFileSync(file, "utf8").replace(/^\uFEFF/, "")));
  return new Map(lines.map(readPin).filter(Boolean).map((pin) => [pin.action, pin]));
}

function listFiles(directory) {
  return readdirSync(directory, { withFileTypes: true }).flatMap((entry) => {
    const path = join(directory, entry.name);
    return entry.isDirectory() ? listFiles(path) : [relative(source, path)];
  });
}

function stop(problem) {
  console.error(`FAIL changelog add-on: ${problem}; nothing changed`);
  process.exit(1);
}

function isTaken(path) {
  try {
    lstatSync(path);
    return true;
  } catch {
    return false;
  }
}

const names = listFiles(source).sort();
const present = names.filter((name) => isTaken(join(root, name)));
if (present.length > 0) stop(`already present: ${present.join(", ")}`);
for (const name of names) {
  for (let parent = dirname(name); parent !== "."; parent = dirname(parent)) {
    const path = join(root, parent);
    if (isTaken(path) && !(existsSync(path) && statSync(path).isDirectory())) stop(`${parent} is not a directory`);
  }
}
const makefile = join(root, "Makefile");
if (!existsSync(makefile) || !/^-include changelog\.mk$/m.test(readFileSync(makefile, "utf8"))) {
  stop("the Makefile has no line `-include changelog.mk`");
}

// Read before copying, so the add-on's own pins are not counted.
const pins = currentPins();
const created = [];
try {
  for (const name of names) {
    const target = join(root, name);
    const directory = mkdirSync(dirname(target), { recursive: true });
    if (directory) created.push(directory);
    copyFileSync(join(source, name), target, constants.COPYFILE_EXCL);
    created.push(target);
  }
  const target = join(root, workflow);
  const lines = readFileSync(target, "utf8").split("\n").map((line) => {
    const own = readPin(line);
    const current = own && pins.get(own.action);
    return current ? `${own.key}${current.value}${current.comment}` : line;
  });
  writeFileSync(target, lines.join("\n"), "utf8");
} catch (error) {
  for (const path of created.reverse()) rmSync(path, { recursive: true, force: true });
  stop(error.message);
}

console.log(`ok   changelog add-on: ${names.length} files installed`);
console.log("next: follow 'Turn it on' in changelog.d/README.md");
