# Makefile hooks of the changelog add-on. The root Makefile includes this file.
.PHONY: changelog-advisory changelog-check

ci: changelog-advisory

changelog-advisory: verify
	@echo "==> changelog fragments (advisory)"
	@if [ -n "$(BASE)" ]; then \
		node scripts/changelog.mjs check --manifest .github/changelog.json --base "$(BASE)" --head HEAD --event local --advisory || echo "changelog advisory check failed; this is advisory only"; \
	else echo "changelog: BASE is empty; advisory range skipped"; fi

## changelog-check: Strict local check of changelog fragments against BASE
changelog-check:
	@if [ -z "$(BASE)" ]; then echo "changelog-check requires BASE=<ref>"; exit 2; fi
	node scripts/changelog.mjs check --manifest .github/changelog.json --base "$(BASE)" --head HEAD --event local --strict
