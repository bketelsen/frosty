# Changelog add-on

Optional release-note fragments: a checker, its tests and an advisory
workflow. Nothing here runs until you install it. From the repository root:

```sh
node addons/changelog/install.mjs
```

The installer copies [files/](files/) into the repository, gives the workflow
the action pins your workflows use now, and refuses to overwrite a file. If it
cannot install every file, it installs none. Then follow
"Turn it on" in [the fragment guide](files/changelog.d/README.md), which is
installed as `changelog.d/README.md`.

A project that does not want the add-on can delete `addons/` and
`test/addons.test.mjs`. Delete the links to them too: the `addons/` row in
`README.md` and in `docs/design/agent-ready-repository.md`, and the changelog
bullet in `AGENTS.md`.
