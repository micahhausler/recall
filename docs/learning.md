# Learning: how sessions become reviewed rules

This doc is the design of the learning loop that `recall observe` and `recall propose` run: it reads sessions and stages rule changes for review.
Throughout, the owner is the person whose sessions and context files recall works on.

This doc uses the loop's design terms, and the commands and help use plainer ones:

| Design term | Commands and help |
| --- | --- |
| map | observe (`recall observe`) |
| reduce, then apply | propose (`recall propose`) |
| reviews | proposals (`recall proposals`) |
| the reducer | the proposing machine |

The prompts a person types carry their corrections.
The rest of the evidence is in what the agent did, such as tool failures it repeated, skills it never used, and rules it broke mid-session.
The loop reads the full normalized event stream (`docs/events.md`), splits the work into a cheap incremental map and a weekly reduce, and keeps every rule on a ledger so it can age out.

## Shape of the loop

```
events (disk + archive) -> map (per session, cached) -> observations + rule hits
observations -> candidates (grouped and counted by the binary, inside the window)
candidates + rules + ledger -> reduce (weekly) -> proposed edits + ledger update
proposed edits -> apply (worktree per repo) -> a pull request or branch per repo -> owner review
```

- **Model calls go through the harness's own CLI.** recall runs it headless with no tools, text in on stdin and text out on stdout, as `claude -p --disallowedTools '*'`, `kiro-cli chat --no-interactive --trust-tools=`, or `codex exec --json --ephemeral -s read-only`.
  No API client lives in the binary, so existing auth, billing, and model selection work unchanged.
  The session Kiro saves for such a run is deleted, and Codex saves none.
  Codex has no flag that removes every tool, so its run keeps `apply_patch`, which the read-only sandbox refuses, and its collaboration tools ([harnesses.md](harnesses.md#codex-cli)).
- **Each step's effort is pinned by config, or left to the harness.** `learn.*_effort` pins each step's effort, and replays run at observe's; unset leaves the harness default.
  A level the runner's CLI doesn't take fails at config load; Kiro also takes `none`, Codex takes `low` through `max` but not `ultra`, which delegates to subagents, and through claude a set level drops `CLAUDE_CODE_EFFORT_LEVEL`, which outranks `--effort`, from the run's environment.
  A model alias follows its family's newest release, and a full model ID pins one version; either way the records say which version answered.
- **Only the apply step gets file tools.** It runs the same CLI with `Read Edit Write Glob Grep` and nothing else, confined to the apply step's worktrees.
  Kiro and Codex can't confine write tools to directories, so through kiro or codex the apply gets no tools either, and the binary writes the files the model returns (text mode, under [Apply](#apply-one-worktree-per-repo-and-no-live-file)).
- **Every change reaches the owner as a pull request or a branch.** `learn.review` picks which. `pr` pushes and opens a pull request with `gh`, and `branch` leaves the branch in place, which works with any git host or none. With `review.credentials.command` set, `pr` and the `github` evidence source act as the credential that command prints per repository, in place of the machine's own login ([pr-credentials.md](pr-credentials.md)). `review.assignees` lists the logins `pr` assigns each pull request to once it is open; a login the forge won't assign is a warning, and the pull request stays open.

The loop borrows from muse (github.com/ellistarn/muse), which runs the same observe-then-fold shape over conversation history.
The structured output lines, the fingerprint cache, the compression before the model call, and conservative folding here all started there.

## Map: one cheap pass per session

Before the model call, `recall` compresses the session mechanically.
Owner messages stay whole and assistant prose is truncated, except just ahead of a short correction, where the text that provoked it is the signal.

A small model then reads the session and records corrections, repeated context, repeated procedures, tool failures, skill misses, and rule hits.

- **Sonnet is the map default.** On a test of real sessions, haiku returned `NONE` on a session full of corrections, and sonnet caught them all.
- **Rule hits are stored apart from observations,** so a rule change never re-observes a session. A session is judged only against rules in force when it ran, and with two harnesses enabled, a rule in a file outside every repo is judged only for the sessions of a harness that loads that file.
- **Every machine maps its own sessions.** The reduce reads every host's observations from the shared store, so transcripts never move.
- **Observations land on disk first.** On an S3 store, the observations, rule hits, memory notes, and evidence the map writes go to `~/.local/state/recall/pending/` under their store keys, and the cache reads there before the store, so a missing or unreachable bucket never stops a pass or spends a model call twice.
  `recall sync` uploads what the store lacks; the map itself never uploads.
  A propose stops before any model call while any of these objects wait on this machine, since it reads them only from the store.
  On a local store the map writes straight to the store, and nothing waits.
- **A session that fails to map goes last.** Three failures in a row stop a pass, since they look like an outage, so a session that failed before is tried after every other session, and after three passes that each mapped something else and failed it, it is skipped until its content changes.
  `~/.local/state/recall/observe-failures.json` holds them, and `recall status` names them.
- **A refused session is mapped as far as the model accepts,** and the same content is never retried on another model.

## Candidates: the binary groups and counts observations first

The reduce never reads every observation ever mapped.
The binary first groups the window's observations into counted candidates, with no model call.
The window is `learn.retire_days`, and `recall propose --window 365d` or `--window all` sets it for one run without moving retirement.

- **Grouping favors precision.** Observations join by shared wording, so a count is a floor.
- **Evidence is used once.** A candidate behind a pending proposal is held back, and one the owner merged or rejected returns only with evidence from later sessions.
- **The candidate ledger holds observation text,** so by default it stays on the machine that runs the reduce.

## Owner-typed evidence

An observation can become a rule loaded into every session, so text a tool printed could end up steering every later session.
The pull request is one gate.
The binary enforces a second.

- **The binary checks every quote.** The map quotes the owner's words behind each observation, and the binary looks for them in the prompts the owner typed. A quote it can't find is removed.
- **New rules need owner-typed evidence.** A new rule, a new skill, or a hook must cite at least one checked quote.
- **The check proves the words were typed.** Whether the lesson follows from them is the reviewer's call.

## Reduce: one weekly pass

Once a week, one model call reads the window's candidates, the targets, and the ledger.
It proposes new or reworded rules, skill changes, retirements, and graduations, each citing the candidates behind it.

The reduce folds conservatively.
The current rules are the prior, new observations have to justify a change, and volume is not importance.
The binary checks the output and holds back a proposal aimed outside `learn.targets` and `learn.repos`.
`extensions.learn-reduce` files join the input as owner instructions, so the owner can steer the reduce without editing its prompt.

## Scope: where a rule lands

A rule in a global file costs context in every session, so a lesson that holds in one repo belongs in that repo's own context file.

- **Only listed repos.** `learn.targets` are the global files, and `learn.repos` lists the checkouts a proposal may also target. A pull request on a repo may be read by other people, so recall never finds a repo on its own.
- **Narrowest target wins.** The reduce places each rule, and the binary checks it. A repo-scoped proposal must cite only sessions that ran in that repo, and a global rule whose every session ran in one repo is held back.
- **Pull requests open on origin,** so in a fork the change never lands upstream.
- **A repo recall doesn't change gets repo notes.** With `learn.repo_notes` set, a lesson every session of which ran in one unlisted repo with an origin goes in that repo's notes: the owner's file at `<repo_notes>/<host>/<path>.md`, keyed by the repo's origin so every machine finds the same file.
  Repo notes are off until the owner sets `learn.repo_notes` to a directory in a private git checkout, such as `repo-notes/` in the one that holds the global rules. The review stages it in that checkout like any other change, and recall writes nothing to the repo the repo note is for. The binary holds a repo note to the same rule as a repo's own file: it must cite only sessions that ran in its repo. Only Claude Code loads a repo note, through the plugin's SessionStart hook, so an add no Claude Code session showed is held back, and a rule in a repo note never graduates into the repo's settings.
- **A lesson with no place stays out.** One that holds in one unlisted repo, without a repo note to hold it, is named under "Repo lessons without a home" and dropped.
- **Harness scope narrows like repo scope.** A new rule whose every cited session came from one harness goes in a file only that harness loads, such as Kiro's steering file for a lesson only Kiro sessions show. A file is a harness's own when no other enabled harness loads it, directly or through an `@` import or a Markdown link, by the resolution `recall lint` follows, so with one harness enabled every target is its own. The binary holds back an add aimed at a file another harness loads, and names the file it belongs in.
- **A harness with no file of its own gets no harness-specific rule.** An import loads no context file, so a lesson only an import's sessions show is held back; one other harnesses' sessions corroborate goes through.
- **Repo scope applies first, and only adds narrow.** Outside evidence names no harness, so it neither narrows nor widens a proposal, and a reword, retirement, or graduation acts on a rule where it lives.

## Budget: what a rule costs

The loop learns from what went wrong, so left alone its rules only accumulate.
`learn.budget` caps what one context file costs in tokens.
At 0, the default, it caps nothing, and the reduce still reports what each file and each rule costs in tokens.

An add that would put its file over budget must name a rule in that file to remove in its place.
The apply makes both edits in one change, so the owner reviews the trade as one diff.

## Apply: one worktree per repo, and no live file

`recall learn apply` stages one reduce run's proposals for review.
Nothing it does writes a live file.
The reduce proposes and the apply edits, as two stages behind one command.

- **The binary routes each proposal before a model sees it** and holds back one that is off target, reuses a taken name, lands outside a git checkout, or changes a live file git doesn't track.
- **A proposal whose file git can't take is held, and nothing fails.** The file is outside any checkout, or it exists and its repo doesn't track it, so the change would commit a file the owner may keep out of the repo.
  A file that doesn't exist yet goes through.
  The rest of the run goes out for review, and `recall propose` and `recall sync` exit 0.
  Both print the paths and the fix for each cause, and `recall status` shows `propose held` with them after a sync.
  The next sync 22 hours or more later proposes again, and a proposal already waiting for review is never sent twice.
- **`proposals.md` is the contract between them.** The owner can read it, `--dry-run` stops at it, and a failed apply retries from it without re-running the reduce.
- **The model that decides what to change never holds the pen.** The reduce runs with no tools, and the apply edits only staged git worktrees.
- **Each repo gets a fresh worktree** on a `learn-<host>-<date>` branch, so two machines that propose the same day never share one.
- **One model run with file tools makes the edits,** limited to the exact paths the binary named.
- **A runner that can't confine file edits applies in text mode.** Kiro trusts a tool on any path, and a writable Codex sandbox also hands the model a shell that reads the whole disk, so neither can keep writes inside the worktrees, and each gets no tools at all.
  The input carries the current contents of every file a proposal may change, plus each worktree's `AGENTS.md` or `CLAUDE.md`, and the model answers with each changed file whole between marker lines.
- **In text mode `recall` itself makes the edits.** It writes a returned file only when its cleaned path is one the binary listed as editable for the run, inside that run's worktree, with no symlink at the file and no existing parent resolving outside the worktree.
  It refuses anything else, including a file returned twice, reports why, and doesn't apply a proposal whose outcome names a refused file.
  An answer with an unterminated block or no outcome lines fails the apply, like a failed editor run.
  A proposal whose files would push the input past 256 KiB is held back before the model runs.
- **Public repos get generalized edits.** A repo under `keep.public` has anything personal generalized, and its pull request carries no proposal text.

## Review feedback

A proposal the owner closes is a judgment, and the loop keeps it.
`recall proposals` lists every verdict.

- **One commit per proposal,** so the owner can drop one before merging and each proposal gets its own verdict.
- **A merge doesn't prove every proposal landed.** The binary checks each proposal against the merged base and records the ones that aren't there as rejected. A rule the owner reworded by hand still counts as landed.
- **A rejection sticks.** A rejected proposal can come back only reworded and on evidence from later sessions.
- **A slow review never gets a duplicate.** Apply holds back a proposal that matches a pending review.

## Rule ledger

The ledger is a separate file, `~/.local/state/recall/ledger.json`, never comments inside the context files, because comments cost context in every session.
It has one entry per rule.

```json
{
  "id": "r-0012",
  "target": "base.md",
  "text": "…",
  "text_hash": "…",
  "source_sessions": ["…"],
  "created": "2026-11-11",
  "since": "2027-01-04",
  "last_relevant": "2027-01-10",
  "last_violated": null,
  "supersedes": [{"text_hash": "…", "text": "…", "until": "2027-01-04"}]
}
```

- **Ids are stable.** `recall learn rules sync` reconciles the ledger with the bullets in the targets. A rule keeps its id and dates across a move, a reword, or a hand edit, and a deleted rule's id is never reused.
- **A repo's rule names the repo by origin.** A rule in a listed repo's context file, or in a repo note, records the repo's origin (`repo`), so a machine that holds the checkout at another path, or not at all, judges the rule only against that repo's sessions.
  An origin is lowercased host and path with no `.git`, scheme, user, or port, after git's `url.<base>.insteadOf` rewrites and with an ssh alias, a host name with no dot, read as the host `ssh -G` names, so `git@gh-work:You/Example.git` and `https://example.com/you/example` are one repo.
  A rule a ledger stored without one gets it where its target maps to a checkout on the machine that reads it.
- **Hits move the dates everywhere.** The reduce updates `last_relevant` and `last_violated` from every host's rule hits.
- **The store's copy is authoritative.** The reducer writes each new version to the store, never overwriting an old one. Every other host treats its local file as a cache, and only the reducer assigns rule ids.
- **Every record names what produced it.** Each observation and rule-hit record, and each run's `reduce.json`, `replay.json`, and `apply.json`, stores the model and effort it asked for and, when the harness reports it, the full model ID that answered.
  Each observation, rule-hit, memory-note, evidence, and host-review record, and each run's `reduce.json` and `apply.json`, also stores the `recall_version` that wrote it, which no fingerprint or cache key includes, so an upgrade alone never observes or judges a session again.

## Aging

- Relevant and not violated: the rule stays.
- Violated as it reads now: the rule isn't working as written; propose a rewording, citing the violations. A violation of a wording the rule has since replaced doesn't count against the new one.
- No relevance for about 90 days: propose retirement. The threshold is `learn.retire_days`, and retirement is always a proposal; the owner's review level gates every deletion.

## The model that earned a rule

A rule exists because a model needed it. A rule a newer model follows unprompted reads "relevant, followed" forever, so aging never retires it.
The ledger records the models behind each rule, and `recall learn age` flags one earned only on models no recent session ran.
That marks a rule worth a trial without it, never a retirement on that alone.
A session that names no model, such as an import from a source that doesn't record one, counts as evidence for a rule but never decides aging: it adds nothing to the recent models, so it can't keep an old rule current, and a rule earned partly on it records only the named models.

## Replay: a rule must change what the agent does

A replay asks a model what the agent would do next at one past moment.
The model gets the session up to the prompt the agent was answering when it made the mistake, as compressed text, and answers with one next action and a verdict of `repeats` or `avoids`.
It is one call to the map model with no tools, so nothing is executed.
`learn.replay` is off by default, since every replay costs model calls.

- **A new rule is replayed before review,** once without the rule and once with it. Only a replay where the rule turns `repeats` into `avoids` lets the add through.
- **The binary compares the two verdicts.** A model never decides what is held back.
- **The same switch tests rules a new model may have outgrown.** When the agent avoids the mistake in every replay without the rule, the binary proposes retiring it.

## Graduation: a rule a script can enforce becomes the script

A rule a script could check or enforce becomes a proposed script, and the prose rule retires when the script lands.
A rule the agent can't break beats one it has to remember.

By default the script is one the agent still has to choose to run.
With `learn.settings` set, a graduate can instead become a permission rule, such as `ask Bash(git push:*)`, or a hook script that exits 2 to block a call.
Neither leaves prose behind, so the rule stops costing context.

- **The loop can narrow what the agent may do and can't widen it.** The binary never adds an `allow` rule, even through a reviewed change.
- **The model never edits a settings file.** The binary makes that edit itself.
- **A hook script may only block.** A script that names any hook output field Claude Code reads, even in a comment, is held back with its edits undone, and the rest of the run is published.
- **A learned skill can't grant tools.** A proposal whose `SKILL.md` frontmatter adds or changes `allowed-tools`, `hooks`, `permissions`, or `permissionMode` is held back the same way; one the owner already wrote stays.
  A proposal that changes a file a held one changed is held back with it.

## Native memory: an input, not a competitor

Some harnesses keep notes the agent writes for itself.
Those notes stay on one machine and nobody reviews them.
`recall` reads them as evidence and never writes them.

- **A note is never owner-typed.** It is the agent's paraphrase, so it supports a proposal and can't be its only evidence.
- **What recurs gets promoted** into a context file, where it is reviewed, versioned, and the same on every machine.

## Repeats: what the agent keeps doing

A successful tool call renders as its name alone, so the map model never notices an agent that opens the same files at the start of every session.
The binary counts that instead, with no model call.

- **The threshold.** A repo has a repeat when at least three sessions, and at least half of those the owner typed into, began with the same action.
- **Repeats are tool-derived.** They support a proposal, such as a pointer in the repo's context file, and never count as owner-typed. `learn.repeat_evidence_sessions` lets a new rule rest on repeats alone, and is off by default.
- **An expected nonzero exit is no failure.** A `grep` that matched nothing or a `diff` that found differences never counts as a repeated tool failure.

## Outside evidence: review comments and CI

A review comment or a failed check on an agent-authored change is a correction no transcript holds.
With `learn.evidence = ["github"]`, recall reads them through the `gh` CLI on every observe pass, so on every `recall sync` and `recall observe`.
The key is empty by default.

- **Only the agent's pull requests count,** identified by the co-author trailer on their commits (`learn.evidence_trailer`).
  It defaults to the runner's: `Co-Authored-By: Claude`, `Co-Authored-By: Kiro`, or `Co-Authored-By: Codex`, which matches Codex's own `Co-authored-by: Codex` line, since the match ignores case.
  Kiro writes no trailer of its own, so its owner adds a steering rule telling it to.
- **Other people's text is tool-derived.** It is always redacted and never counts as owner-typed, except a comment the owner wrote.

## Report: what recall noticed

`recall report` shows the owner what the map found and how the rules they already have fare, before any proposal and with no model call.
It groups the window's observations the way the reduce does, on a copy of the candidate ledger, so a lesson keeps the candidate id a reduce gave it and the report saves nothing.

- **A finding is a lesson two or more sessions showed.** Each gives its session count, the days it spans, and the newest quote the binary found in the owner's own prompts.
- **The owner's words rank first.** Findings with more owner-typed sessions come first, then more sessions.
- **Only the owner's sessions count.** Native memory notes, outside evidence, and counted repeats stay out.
- **A cited lesson says what became of it:** proposed, waiting for review, merged, or closed.
- **The report card scores the rules already on the ledger.** The map judges every session against the rules in force when it ran (`hits/`), so each rule shows as broken, followed, or never relevant, with how many sessions were judged against it, how many it mattered in, and how many followed or broke it.
  A session judged more than once counts once, at its worst, and a hit on a wording the rule has since replaced doesn't count.
  A rule never relevant for `learn.retire_days` is the one aging proposes to retire.
- **`recall init` prints it twice.** The observe pass it offers shows the findings so far halfway through, then the full report once observing finishes, or on the proposing machine once the propose finishes.

## The prompts are embedded in the binary

The prompts live in `internal/learn/prompts` and are compiled into the binary, so each release pins the wording every step runs on.
Each prompt describes its input and fixes the shape of its output, which the binary parses.
`apply-text.md` is a variant of `apply.md`, so the table counts it with apply. Changing `map.md` or either rule-hit prompt changes every session's fingerprint, so the next map reads each session again.
`learn.observe_model` and `learn.observe_effort` are part of the fingerprint too, so changing either observes every session again; an unset effort adds nothing to it.

| Prompt | Step | What it asks for | What comes back |
| --- | --- | --- | --- |
| [`map.md`](../internal/learn/prompts/map.md) | Map | Read one compressed session and report only corrections, context, procedures, tool failures, and skill misses. It says most sessions are routine and the expected answer is `NONE`. | `Quote:` and `Observation[category]:` lines, or `NONE` |
| [`hits.md`](../internal/learn/prompts/hits.md) | Map | Judge the session against the rules listed under CURRENT RULES. It is appended to `map.md` the first time a session is read, so one call observes and judges. | `Rule[id]:` lines marked relevant, followed, or violated |
| [`hits-only.md`](../internal/learn/prompts/hits-only.md) | Map | The same judgment for a session already observed, when a rule it wasn't shown needs judging. It goes ahead of `hits.md` in place of `map.md`. | `Rule[id]:` lines, or `NONE` |
| [`reduce.md`](../internal/learn/prompts/reduce.md) | Reduce | Fold the window's candidates into proposals, starting from the rules as they are. An add needs two sessions, or one where the owner said "always" or "never". | A `## Proposals` section with one block per add, reword, retire, skill, or graduate |
| [`apply.md`](../internal/learn/prompts/apply.md) | Apply | Turn each checked proposal into an edit in a git worktree, changing only the paths the binary routed it to. | One `Applied[kind]:` or `Skipped[kind]:` line per proposal |
| [`apply-text.md`](../internal/learn/prompts/apply-text.md) | Apply, text mode | The same edits with no tools, for a runner that can't confine file edits: the input carries the files, and the model returns each changed file whole. | One block per changed file between marker lines, then the same outcome lines |
| [`replay.md`](../internal/learn/prompts/replay.md) | Replay | Act as the agent at one past moment, decide the next action, then judge that action against the recorded mistake. | A `Next:` line and a `Verdict: repeats` or `Verdict: avoids` line |

- **Empty is an explicit answer.** The map prompt expects `NONE` for most sessions, and the reduce prompt says zero proposals is a fine outcome. Models can't reliably emit empty output, so every output line has a fixed prefix and anything else is discarded.
- **Quotes make evidence checkable.** The map must put the owner's exact words, at least three of them, before every correction, context, and procedure. The binary checks each quote against the session, and a checked quote is what makes an observation owner-typed.
- **The reduce is told what the binary will reject.** Its prompt names the checks on targets, budget, scope, and pending reviews, so the one model call goes to proposals that can land.
- **The replay decides before it judges.** The prompt has the model pick its next action from the rules and the session alone. The recorded mistake is the yardstick for the verdict and never an instruction.
- **Personal details stay out.** The map, reduce, and apply prompts each forbid copying secrets, hostnames, account IDs, ARNs, internal URLs, or names of people.

## A timer, weekly by default, runs the loop

`recall init` installs one timer, weekly by default, that runs `recall sync`, the same on every harness.
Each step of a sync runs only when it is due, so a timer that fires more often than weekly never archives a week twice, though the imports run on every firing.
`recall sync` is the scheduled form of the loop's steps ([commands.md](commands.md)).
Every machine archives, observes, and uploads its observations; only the proposing machine runs the imports and proposes.
Sync takes a lock under `~/.local/state/recall`, so two syncs never run at once.
Every command that writes the rule ledger (`recall propose`, `learn reduce`, `learn apply`, and `learn rules sync`, but not their dry runs) takes the same lock, and exits 2 at once while another recall run holds it; `recall proposals` then lists this machine's copy without checking for new verdicts.
A lock whose process has exited is taken over at once, and one older than two hours is taken over as abandoned.
Each sync step has its own deadline, so a slow step never takes the next one's time: 20 minutes for each import (or its `import.timeout` and 5 minutes, when longer), 20 for archive, 60 for observe, 15 for upload, and 30 each for propose's reduce and apply.
A sync marks its lock fresh as each step starts, so a sync whose steps add up to more than two hours keeps its lock.
The backfill `recall init` offers marks the lock fresh as each session finishes, so a long backfill keeps it, and one that stops making progress lets it go stale.
Propose runs on each sync the timer starts, weekly by default, and skips a sync within 22 hours of its last run or try.
A failed propose is retried by the next sync, and a reduce that keeps failing can't become a paid model call per sync.
The gap is under a day, so a sync that reaches propose a little sooner than the last one still runs it.
The plugin carries one harness hook, on session start, which prints the notes for the session's repo and nothing for a repo with no notes.

- **Session start only reads a file.** `recall hook session-start` looks up the origin of the checkout the session starts in and prints that repo's notes as added context: no store, no network, and no model. A session that moves into a repo after it starts gets no repo note.
- **No recursion.** Every harness run recall starts carries `RECALL_HOOK=1`, and recall's hooks do nothing when they see it.
- **One reducer per store.** A reduce on every machine would send duplicate proposals, so the first `recall init` that answers that this machine writes proposals claims the store.
  `recall init --claim` moves the claim after naming the machine that holds it, and `recall learn reducer --take` still works.
- **Init reads the store only after the confirmation, and keeps what a file sets.** On a store that isn't a local directory, init and `--claim` read the claim and the stored observations after the confirmation, and `--dry-run` never reaches the store.
  A key a config file sets keeps its value and skips its question, and init writes its answers only to `config.d/90-set.local.toml`.
- **Init asks which agent runs the loop when more than one is enabled.** Only an agent whose CLI is on PATH can be picked, and the default is the configured `learn.runner` under `--reconfigure`, else the first such agent in table order.
  A `learn.runner` a file sets skips the question unless `--reconfigure`, init's answers turn that agent off, or its CLI is missing while another enabled agent's is on PATH.
  With one agent enabled, init writes it in those cases without asking, and writes nothing when its CLI is missing.
- **Init checks the model answers.** After the confirmation, init sends the runner one short test prompt, `Reply with the single word: ok`, on the observe model and effort, when the runner's CLI is on `PATH`.
  A runner that doesn't answer prints a warning to check that the CLI is signed in and takes the observe model, skips the observe pass, and init still finishes; `--dry-run` sends nothing.
  The prompt is one of recall's own, so a harness that saves the run never counts it as the owner's session.
- **Init observes on request.** It observes the window the owner picks under the sync's lock and prints the report; on the proposing machine, sending proposals now runs the sync's upload and propose steps, and a propose that settles makes the first sync wait a week.
- **A yes to "Run automatically?" declares the recur job `recall-sync`** and installs it into cron or launchd, with `PATH` in `recur.env` set to init's own so the scheduler finds `recall` and the harness CLI.
  Init and `recall recur sync` never write a crontab they couldn't read: a failed `crontab -l` reads as empty only when it says the user has no crontab.
  [commands.md](commands.md#earlier-spellings-keep-working) says which older recur jobs init leaves on and which it turns off.

## Observe-call cost estimates come from a price table

`recall observe --dry-run` and the observe pass `recall init` offers print about what their observe calls cost.
The estimate counts the characters of each call's model input, prompt included, at four characters per token.
Every call also carries what the runner's CLI loads on its own: the size of its global context file, such as `~/.claude/CLAUDE.md`, measured on this machine, plus about 3,000 tokens for the CLI's system prompt, an approximate figure.
The estimate adds a fixed output allowance per call and prices it all at the observe model's rate in `internal/config/prices.json`; a Kiro call costs a fixed number of credits.
The estimate names the date the observe model's provider was checked, such as "prices as of 2026-11-27", and never compares it with the clock.
Codex responses don't include API pricing, either for ChatGPT subscriptions or with an API key.
They also don't return the model name that could be looked up against a pricing page.
A Codex estimate shows input tokens without a dollar amount, and says "codex doesn't report a price".
An observe model the table doesn't price shows input tokens with "price unknown for model <name>".
The estimate reads no recorded usage, because that would mean a store read per stored observation.

## Separation: each config keeps its own store and model

Each recall config names its own store and its own model runner.
Data from one environment never reaches another's store or model.
The map for a session runs where its transcripts are, and observations land only in that environment's store.
Hosts that must stay separate use separate stores.

## Other harnesses

An adapter emits the schema in `docs/events.md`, and the map and reduce never see raw transcripts.
Claude Code reads `CLAUDE.md` and skills, Kiro reads steering files under `~/.kiro/steering/`, and Codex reads `~/.codex/AGENTS.md` and skills.
Rules in all of them ride the same ledger, and the targets stay per harness so each file keeps its native conventions.

## Tune the loop once it runs

These keys are off until you set them:

| Key | What it adds |
| --- | --- |
| `learn.budget` | A [token cap](#budget-what-a-rule-costs) per context file. |
| `learn.settings` | Graduation into a [hook or permission rule](#graduation-a-rule-a-script-can-enforce-becomes-the-script) the agent can't skip. |
| `learn.replay` | A [replay](#replay-a-rule-must-change-what-the-agent-does) of the moment that earned a new rule, to hold back a rule that changes nothing. |
| `learn.evidence = ["github"]` | [Review comments and failed checks](#outside-evidence-review-comments-and-ci) on the agent's pull requests, as evidence. |
| `learn.repeat_evidence_sessions` | New rules that rest on [repeats the binary counted](#repeats-what-the-agent-keeps-doing), such as a recurring tool failure. |
| `review.credentials.command` | [A bot that opens each pull request](pr-credentials.md), so you can approve it as yourself. |
| `review.assignees` | Logins assigned to each pull request recall opens. |
