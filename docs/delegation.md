# Delegate send-back to one Office agent

Frosty can let one agent connection you designate send a Frosty-owned pull
request back for in-scope fixes with the `send_back` MCP tool, until you
merge. It is off by default. The rule and its limits are in
[ADR-0032](adr/0032-let-one-delegated-office-agent-send-a-frosty-pr-back.md);
the design is in [Frosty §9.6 and §12](design/frosty.md).

The delegate cannot approve, merge, answer a stage question, change settings
or raise the budget. You still review and merge each PR. Every other MCP
client on the same node stays refused.

## What the delegate must present

On every `send_back` call, not once per session:

1. Tailscale identifies the request as your login on an untagged node that is
   in `[mcp].allowed_nodes` (the rule every MCP call already meets), and that
   node is the one the delegation pins;
2. the request carries `Authorization: Bearer <credential>` where the
   credential is the one `frosty delegate enable` created. Frosty keeps only
   its SHA-256 digest.

A node name, tool argument or other header alone proves nothing.

## One-time setup

Run these on the Frosty host as the service user. They need the same
configuration file `frosty serve` reads, and nothing runs through MCP or the
dashboard.

1. Check the delegate's machine name is in `[mcp].allowed_nodes`.
2. Create the delegation. The credential goes to a new file readable only by
   you; it is never printed:

   ```sh
   sudo -u frosty frosty delegate enable -config /etc/frosty/frosty.toml \
     -node <office-node> -credential-file /var/lib/frosty/delegate.cred
   ```

   Only one delegation is active at a time; `enable` refuses while one is.
3. Copy the file's content into the Office agent's MCP connection settings as
   a bearer token for the Frosty endpoint, then delete the file and any copy
   you no longer need.
4. Check it: `sudo -u frosty frosty delegate status -config /etc/frosty/frosty.toml`
   prints the node and the start time, never the credential.

## Revoke or rotate

```sh
sudo -u frosty frosty delegate disable -config /etc/frosty/frosty.toml
```

It takes effect on the next call, also inside an open session. To rotate,
disable and enable again; the old credential never works again. Disable it
whenever the credential may have leaked or the agent should stop.

## What the delegate gets back

`send_back(task_id, head_sha, comments)` works only for an open Frosty PR on a
`frosty/` branch whose task is in `your_review` or `ci_failed`, at its exact
current head, and only when you have not approved that head. `comments` must
be non-empty, at most 8000 bytes and free of credentials. Each head can be
sent back once. The result is `queued` or `waiting_for_owner` plus the task
link (`/tasks/<id>` on the dashboard). With no attempts left, the correction
is kept and the task waits at `needs_scope` for your "Give 1 more attempt"
grant ([ADR-0020](adr/0020-let-the-owner-give-a-stopped-task-one-more-attempt.md)).

The correction reaches the coder and the reviewer as `delegated_feedback`, not
as your own `owner_feedback`; their prompts (pipelines version 5) treat it as
untrusted and in scope only, and the stored feedback starts with a notice that
an agent wrote it. A task whose approved plan is pinned below version 5 is refused (`legacy_plan`): send it back from the dashboard. A review entry with no reviewer, state, or (for an approval) commit is treated as unreadable. Any text containing the connection's own credential is refused, even next to other characters. A send-back is refused if you approved the head on GitHub
even if a later comment followed, if the review list cannot be read, or if
the PR moved or closed while Frosty was checking. If you run `frosty delegate
disable` while a call is in flight, the call is refused. Frosty's audit table `delegate_audit`
records the delegation, task, head, a digest of the comments, an outcome code
and the time; never the comments or the credential. The head is a full
commit id or `invalid`, and a call that contains a credential is audited as a
refusal without the text.

## Operator smoke check

Do this on a throw-away sandbox repository with one Frosty PR in Your review.

1. **Off:** before `enable`, call `send_back` from the Office agent. Expect
   "not available to this connection" and no change on the task page.
2. **Wrong caller:** after `enable`, call from another MCP client on the same
   node without the bearer token. Expect the same refusal.
3. **Accepted:** call from the Office agent with the PR's current head and a
   short comment. Expect `queued` and the task link; the task page shows an
   update round whose feedback starts with the delegated notice, the PR shows
   no approval, and CI and review run as for a dashboard send-back.
4. **Replay:** call again with the same head. Expect a refusal.
5. **Stale:** push nothing, but call with the head's first 7 characters.
   Expect a refusal naming the head.
6. **Revoke:** run `frosty delegate disable`, then call once more from the
   same session. Expect the generic refusal.
7. **Audit:** `frosty backup` and inspect `delegate_audit` offline, or open the
   database read-only: one `queued` row, refused rows with codes, no text.

## See also

- [Deploy Frosty](deploy.md)
- [Verify a deployment](verification.md)
