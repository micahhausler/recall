---
name: archive-chats
description: Check or run recall archive, which uploads coding-agent transcripts to the store once a week, one zstd tarball per machine per week, for later analysis. Use when I say "archive my transcripts", "back up my chats", or ask whether this machine's uploads are working. Setup is recall init, which I run in a terminal.
allowed-tools: Bash(recall extension archive-chats)
---

`recall archive` uploads each finished week missing from the store, and `recall archive build WEEK OUT` writes one week's tarball locally; `recall archive -h` documents both, and `recall archive-chats run` and `build` are the same verbs.
Objects land at `s3://<bucket>/<harness>/<host>/<year>/W<week>.tar.zst`.

**Setup** is `recall init`, run by me in a terminal: "yes, and other machines will join" sets up the S3 bucket and prints the IAM policies, and `recall init --join s3://<bucket>` adds another machine, asking for its run profile; tell me to run it, and don't run it for me.

**Checks.** `recall status` shows the store, its profile, the account its config names, and this machine's uploads; `recall config doctor` checks the run profile's credentials can write to the bucket, after asking.

**Status.** `recall sync` archives each week when due; `recall status` shows its last run. A missed week is caught up by the next run, within the 4 weeks each run checks, and `recall archive --lookback N` reaches further back.

**Redaction.** On by default; `recall config set archive-chats.redact false` turns it off, only if I want the archive byte for byte.

Never create or change IAM users, roles, or policies; never change the bucket's public access block, HTTPS-only policy, or encryption; never delete objects, except the write-check key `recall config doctor` writes and deletes.

## Owner additions

The owner's own steps for this skill, from `extensions.archive-chats` in recall config; follow them where they don't conflict with the steps above.

!`recall extension archive-chats`

If the line above still shows the command rather than its output, run `recall extension archive-chats` and follow what it prints.
