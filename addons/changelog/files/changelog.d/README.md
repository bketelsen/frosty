# Changelog fragments (opt-in add-on)

This directory holds release-note fragments. The add-on starts with no streams
configured, and it never writes a release.

## Grammar

One UTF-8 Markdown file per affected stream per pull request, directly in the
stream directory. The name is `<topic>-<8-hex>.md`: a lowercase topic of
letters and digits joined by hyphens, then a stable random 8-hex suffix chosen
when the work starts. Keep the filename through rebases. The suffix separates
same-topic pull requests. A duplicate suffix in one stream fails validation.

```markdown
### Changed
- The client now rejects reserved app IDs when it connects.
- **Rename any app that uses a reserved ID before upgrading.**
```

Use at least one of `### Added`, `### Changed`, `### Deprecated`,
`### Removed`, `### Fixed` or `### Security`. Each group appears at most once
and has at least one single-line `- ` bullet. Other headings, empty bullets,
continuation lines and the placeholder tokens `TODO`, `TBD`, `FIXME` and
`XXX` are rejected. Blank lines are allowed. Write the effect in plain words
for the person using the product. A required upgrade action is its own bold
imperative sentence ending with a period.

Fragment paths and content are public. Keep agent names and handles out of
both; use a role or a model id when attribution is needed. The owner and the
cross-reviewer check the wording, accuracy, upgrade actions and public
attribution.

## Stream manifest

`.github/changelog.json` is a small declarative manifest. It starts with no
streams, so the advisory checker is inert until you add one.
Add one entry per stream:

```json
{
  "schema_version": 1,
  "streams": [
    {
      "name": "stable",
      "directory": "changelog.d",
      "mode": "stable",
      "tag_pattern": "^v[0-9]+\\.[0-9]+\\.[0-9]+$",
      "scope": ["src/**", "package.json"],
      "ignore": ["**/*_test.go", "**/testdata/**"]
    }
  ]
}
```

- `directory` is relative, without `..`; only `.md` files other than
  `README.md` are fragments.
- `scope` lists the paths whose user-visible changes need a fragment.
- `ignore` removes test, fixture or documentation paths that would otherwise
  be in scope.
- `tag_pattern`, when set, is the stable release-tag shape the renderer's
  caller uses. It is not a tag writer.

A project using the Lodge client stream keeps its own repository and configures
a separate stream, for example `directory: "client/changelog.d"` with
`scope: ["client/src/**", "client/package.json"]`. Its client release tags stay
outside this template; this repository does not edit them.

## Presence and exemptions

An in-scope change needs a fragment. For a change without user-visible impact,
only a repository owner or designated maintainer may apply `no-changelog`;
record one sentence of rationale in the pull request. The same rule covers
Dependabot and other automation. No author or bot is exempt by identity. A
user-visible bot change that cannot carry a fragment moves to a reviewed
replacement pull request.

The advisory checker validates any fragment it is given even when
`no-changelog` is present. Without pull-request metadata (a local run), an
otherwise missing fragment is reported as unclassified, not as missing. A
merge-queue run validates the combined fragment tree and release invariants
without assuming a pull-request label list.

## Check and render

Use the Node version pinned by `mise.toml`; the tool uses only the standard
library and Git subprocesses. Both modes are read-only unless an output path is
given.

```bash
# Advisory pull-request check. Exit 0 for missing/exempt/out-of-scope
# findings; --strict exits 1 for an invalid fragment or manifest.
node scripts/changelog.mjs check \
  --manifest .github/changelog.json \
  --base "$BASE" --head "$HEAD" \
  --event pull_request \
  --labels-json '["no-changelog"]' \
  --strict

# Render a release preview. Never tags, pushes or publishes.
node scripts/changelog.mjs render \
  --manifest .github/changelog.json \
  --stream stable \
  --base v1.2.3 --end HEAD \
  --version 1.3.0 --date 2026-12-01 \
  --output /tmp/release-notes.md \
  --manifest-output /tmp/release-notes.json
```

`check` counts missing, invalid, exempt, out-of-scope and unclassified changes
and prints file/line diagnostics. Its exit meanings are: 0 for a completed
advisory run, 1 for `--strict` with an invalid fragment or manifest, and 2 for
a usage or tool error; missing, exempt and out-of-scope findings never fail a
strict run. The hosted workflow runs `--advisory`, so a bad fragment is reported
but does not turn the job red; `make changelog-check` is the strict local
check. `render` validates the supplied fragments,
orders consumed paths by first inclusion on the first-parent main history and
then by path, and writes deterministic Markdown plus the consumed-path
manifest. An empty range renders an empty file. The caller, not this script,
creates tags, publishes releases or removes fragments.

## Turn it on

1. Add at least one stream to `.github/changelog.json`.
2. Create the `no-changelog` label in repository settings. This is a
   documentation-only bootstrap: do not make the workflow a required status
   during the pilot, and do not grant it write permissions or secrets.
3. Keep `make changelog-check` available for a strict local run. `make ci`
   runs the same checker in advisory mode so a policy finding never changes an
   existing required result.

`make changelog-check` is the strict local proof; `make ci` is the advisory
integration.

The advisory workflow runs on `opened`, `synchronize`, `reopened`,
`labeled`, `unlabeled` and `merge_group`. The job-level guard makes an
`opened`, `synchronize` or `reopened` run start normally, and a `labeled` or
`unlabeled` run start only for the exact `no-changelog` label. An unrelated
label such as `ready-for-human` settles as a skipped job with no runner; the
concurrency group includes the event action so that label-only run cannot
cancel a meaningful check. A merge group validates its combined base and head
without assuming a pull-request label list. If a runner-free skipped run still
races repository label triage, report it before adding a required status or
changing rules.
