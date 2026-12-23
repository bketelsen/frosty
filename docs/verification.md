# Verification on a real deployment

The test suite uses fakes for the tailnet, GitHub, the Stageflow Host, sudo and passkeys. These checks cover what only a real deployment can show. Run them after [deploying](deploy.md), against a **sandbox repository** with both Apps installed, and record each result here: the date, what you saw, and the exact error text where one is expected. Record no hostnames, IDs, tokens or other details of your own setup.

Status: **partly run, 2026-12-20**, on the first deployment (Debian 13, systemd 257, Tailscale tagged nodes, one Stageflow Host, Caddy on a separate tailnet machine). Rows without a result have not been run yet.

## Identity and network

| # | Check | Expected | Result |
|---|---|---|---|
| N1 | Open the dashboard from your own untagged device | Work page; header shows your login and device || 2026-12-20: pass. Header shows the owner login and device name. |
| N2 | `curl https://frosty.<tailnet>.ts.net/` from a shell on the tagged Stageflow VM | Refused (403) || 2026-12-20: pass. 403. |
| N3 | Connect Claude Code to `/mcp` from a device in `[mcp].allowed_nodes`, then from one that is not | First lists tools; second is refused || 2026-12-20: pass. Allowed device: `initialize` and `tools/list` (41 tools). Tagged Caddy node: 403. |
| N4 | `curl -X POST https://frosty-hooks.<tailnet>.ts.net/github/webhook` from your device, then from the Caddy VM with a made-up `X-Hub-Signature-256` | 403 from your device; 401 from the Caddy VM || 2026-12-20: pass. 403 from the owner device; 401 from the Caddy node. The first requests timed out during the TLS handshake while tsnet fetched the certificate. |
| N5 | GitHub App → Advanced → Redeliver a recent delivery | 2xx in GitHub's log; event in Frosty's activity || 2026-12-20: pass, with live deliveries instead of a redelivery. Within a minute of the Caddy site going live, events from both Apps (`check_run`, `check_suite`, `workflow_run`) appeared in Frosty's activity. GitHub's delivery log was not read. |
| N6 | `curl -X POST https://<public hook host>/github/webhook` from outside GitHub's ranges | Refused by Caddy || 2026-12-20: pass. A POST and a GET to the public hook path from a LAN address, outside GitHub's ranges, both got 404 from Caddy. |
| N7 | `systemctl start frosty-caddy-ips` on the Caddy VM twice | First run writes the snippet and reloads; second reports no change || 2026-12-20: not applicable. This deployment pins GitHub's hook ranges in its own Caddy configuration management, so `frosty-caddy-ips` is not installed. |

## GitHub Apps (design §18 items 1–4)

| # | Check | Expected | Result |
|---|---|---|---|
| G1 | Push a commit adding `.github/workflows/probe.yml` with a narrowed `contents: write` installation token | Refused; record the exact error | |
| G2 | Read `GET /repos/<public repo without the App>/issues` with an installation token | Record the status | |
| G3 | Which permission reading required status checks needs: branch protection vs rulesets on the sandbox | Record which endpoint worked with the App's permissions | |
| G4 | Dismiss a review with the App token (`PUT …/reviews/{id}/dismissals`) | Record the status | |
| G5 | Link both Apps on the Settings page | Both show as linked to `github.user_login` || 2026-12-20: pass. Both Apps linked as `github.user_login`; each lists its account's installed repositories. |

## Stageflow Host and checkouts

| # | Check | Expected | Result |
|---|---|---|---|
| S1 | `sudo -u frosty sudo -n -l` | Lists only `frosty stagehelper *` as the stage account || 2026-12-20: pass. Only `(stageflow) NOPASSWD: /usr/local/bin/frosty stagehelper *`. |
| S2 | Ask Claude to submit one small task on the sandbox; approve the batch | Task runs: Implement → Acceptance → Review, progress on the Work page || 2026-12-20: pass. Claude saved the target and draft and submitted the batch over MCP. Round 1: Implement, Acceptance, then Review asked for changes (a real defect); round 2 fixed it and Review approved. About two minutes from approval to publish. |
| S3 | During S2, `ls -l <project root>/.frosty/` | Checkout owned by the stage account; no GitHub credential in its `.git/config` || 2026-12-20: pass. Implement and review checkouts owned by the stage account, mode 0700; `.git/config` has no remote and no credential. |
| S4 | Restart `stageflow` while a task is running | Task reports the interruption and retries within its budget, or stops with a clear error | |
| S5 | Restart `frosty-serve` while a task is running | Task resumes from its stored step | |

## Publishing and CI

| # | Check | Expected | Result |
|---|---|---|---|
| P1 | S2's task after review | Draft PR by the App on `frosty/<approval>`; Frosty's two check runs on the head || 2026-12-20: pass. Draft PR by the App on `frosty/<approval>`; Frosty acceptance and Frosty review checks on the head. |
| P2 | CI on that head | Frosty waits for the required checks on the exact head, then lists the PR under Needs you as "Your review" || 2026-12-20: pass, before webhooks were live: Frosty saw CI pass on its next poll, about a minute after the run finished, and listed the PR as "Your review". |
| P3 | Push a commit to the PR branch by hand | Frosty marks the head as changed; approval buttons refuse the old head | |
| P4 | P2's PR in Your review | Within a minute of every check at the head finishing green, the PR carries `ready-for-human`; core's triage keeps it || 2026-12-20: pass, on the first PR Frosty delivered to its own repository. Frosty added `ready-for-human` 42 seconds after `verify` finished green; the triage run that the label started passed and kept it. |

## Passkeys and merging (design §18 item 5)

| # | Check | Expected | Result |
|---|---|---|---|
| K1 | Register a passkey on a phone with the setup code, then a security key | Both listed; the setup code no longer works || 2026-12-20: partial. One platform passkey registered with the setup code. Phone and security key not tried yet. |
| K2 | Approve a sandbox batch | Prompt names the batch and its fingerprint; tasks queue || 2026-12-20: pass. Batch approved with the passkey; the task started at once. |
| K3 | Approve and merge a sandbox PR | Approved as `github.user_login`; marked ready; merged only after checks started by "ready" pass || 2026-12-20: pass after a fix. The first attempt was refused with "no allowed merge method": REST omits a repository's `allow_*` merge fields for read-only installation tokens (fixed by reading them through GraphQL). Then: approved as `github.user_login`, marked ready, merged 65 seconds later with no new workflow runs and the required check passed on that head. |
| K4 | An authenticator that skips user verification, if you have one | Refused | |
| K5 | Five wrong setup codes before any passkey exists (fresh database on a test instance) | Locked out for 15 minutes; the code itself is unchanged | |

## Keeping PRs current

| # | Check | Expected | Result |
|---|---|---|---|
| R1 | Approve (without merging) a Frosty PR, then push an unrelated commit to its base branch | Frosty replays the change, re-reviews it, dismisses your approval before pushing, updates the PR with a comment, and waits for CI on the new head | |
| R2 | Push a commit that changes a workflow file to a base branch with an open Frosty PR | The PR moves to Needs you naming the workflow file; nothing is pushed | |
| R3 | Send a PR back with a comment | The correction run's review sees your comment; the PR is updated after review | |
| R4 | Make a CI run fail on a Frosty PR; ask Claude to request a rerun; approve it | Passkey prompt names the workflow, event and attempt; only failed jobs rerun | |
| R5 | Ask Claude to review a PR from a fork | Review appears under Advisory reviews; nothing is written to GitHub; Stop cancels it | |
| R6 | A stage asks a free-text question | It appears under Needs you; answering with a passkey resumes the run; Claude can read but not answer it | |

## Delegated send-back

Follow the operator smoke check in [Delegate send-back](delegation.md#operator-smoke-check) on a sandbox repository after enabling a delegation, and record the date and outcome of each step here.

| # | Check | Expected | Result |
|---|---|---|---|
| D1 | `send_back` before `frosty delegate enable`, then from another client on the delegate's node | Refused; task unchanged | |
| D2 | `send_back` from the delegate with the current head | `queued` and the task link; no approval or merge | |
| D3 | The same head again; then after `frosty delegate disable` in the same session | Both refused | |

## Updates

`deploy/update/frosty_update_test.go` runs the update script against fakes: it refuses unverified builds, never moves to an older commit, and restores a build that does not start. These checks cover the parts only the server has: the release job, GitHub's attestation service and the unit's sandbox.

| # | Check | Expected | Result |
|---|---|---|---|
| U1 | Merge a change to `main` | The `release` job publishes `dev`; within five minutes `journalctl -u frosty-update` shows "installed <commit>" and `frosty version` reports it || 2026-12-20: pass, twice. Started by hand after the timer was installed: installed the new build over the hand-deployed one. Then unattended, after merging Frosty's own PR: the `release` job published `dev` about nine minutes after the merge, the timer installed it three minutes and twenty seconds later ("installed <commit>"), `frosty version` reported the commit and the dashboard footer showed it. |
| U2 | `systemctl start frosty-update` right after U1 | Exits without output and without restarting either service: the release is already installed || 2026-12-20: pass, after each U1 run. Result `success`, no output from the script, and `frosty-serve`'s start time unchanged. |

## Backups

| # | Check | Expected | Result |
|---|---|---|---|
| B1 | `systemctl start frosty-backup` | Snapshot in `/var/lib/frosty/backups/`, mode 0600 || 2026-12-20: pass. Snapshot written, mode 0600; daily timer enabled. |
| B2 | Restore a snapshot on a test instance | Frosty starts with the same tasks, settings and linked Apps | |
