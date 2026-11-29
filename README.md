# recall

*Turn your coding agent's session history into memory: rules, skills, and tools you review.*

Every time you interact with an LLM, you spend time and attention steering it toward your goal.
You remember your past sessions, but each new session starts with no memory of your corrections or the model's own failures.
So you end up writing long prompts full of safeguards, hoping to get what you want on the first try.
Some of those safeguards move into rule files loaded into every session, such as `~/.claude/CLAUDE.md` or `~/AGENTS.md`.
That helps, but every line costs context in every session, and someone has to keep the file pruned.

`recall` learns from your agent sessions and turns those lessons into rules, skills, and tools.

It reads your session transcripts with Sonnet by default and observes your corrections, the context you repeat, the workflows you walk the agent through, skills it should have used, and its tool failures, across sessions and across coding agents.
Once a lesson shows up in two sessions, or in one where you said "always" or "never", recall proposes a new or reworded rule, a skill, or a script, and sends it to you as a GitHub pull request or a local git branch.
`recall` never edits a live file: every change waits for your review.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/img/recall-loop-dark@2x.png">
  <img alt="The recall learning loop: agent sessions write transcripts to local disk; every machine archives them and observes them into the store; one machine turns the observations into proposed edits and opens them as pull requests or local branches; you review each change, a closed or dropped change counts as a rejection, and merged changes update the live context the next session reads." src="docs/img/recall-loop@2x.png">
</picture>

## Rules are earned, and you own your context

- **Corrections should stick.** A correction can be a one-off, so recall waits for a second session, or for one where you said "always" or "never".
  After that, you shouldn't have to make it a third time.
- **Rules are earned.** A rule or skill stays only while your sessions keep showing it's needed.
  Every line costs context in every session, so one that stops earning its place goes.
- **You own your context.** You decide how much it changes on its own.
- **Rules graduate to code.** If a script can check or enforce a rule, it should, and the prose rule retires.
  A rule the agent can't break beats one it has to remember.
- **Native memory is an input, not a competitor.** Your harness's own memory notes are evidence recall reads, lints, and promotes from.
  What recurs there earns a place in a reviewed context file that travels to every machine.
- **Memory, and nothing else.** recall captures sessions, archives them, and learns from them.
  A feature that isn't about what your agent should remember belongs elsewhere.

## A timer, weekly by default, does the work, and every change waits for your review

`recall sync` runs each step that is due:

- **Archive:** each finished week of transcripts goes to the store as one compressed tarball per agent and machine.
- **Observe:** a model reads each new or changed session once it has been quiet for 6 hours, and records what it noticed.
- **Propose:** once a week, the proposing machine turns the observations into proposals and stages each one as its own commit in a fresh git worktree, never in a live file.

`recall init` installs a timer that runs `recall sync`, every Monday at noon by default, through cron on Linux or a LaunchAgent on macOS, and only when you answer yes to "Run automatically?".
`recall init --advanced` asks for another schedule, and `recall init --reconfigure` keeps the one already set.
With no timer, nothing runs until you run `recall sync` yourself.
`recall recur check` shows whether the timer matches the config, and `recall recur sync` reinstalls it after its schedule changes.
`recall recur list` shows each job and the file that declares it, and `recall recur run <name>` runs one now.

Proposals change your global context files, such as `~/.claude/CLAUDE.md`, your skills and scripts directories (`~/.claude/skills` and `~/bin` by default), and the context files of the repos you list in `learn.repos`.
`learn.repos` is an allow list: `recall init` asks which of the repos your sessions ran in may get proposals, and recall never adds a repo on its own.
Each of those files and directories has to sit in a git checkout.

Model calls go through your agent's own CLI, such as `claude -p`.
Observing sessions and choosing proposals run it with no tools.
Only the step that writes the proposed edits gets tools, and only file tools confined to its git worktrees, with no shell.
Through Kiro CLI that step gets no tools either, and recall writes the files the model returns.

`recall report` shows what recall noticed, with no model call: each lesson your sessions repeat, with how many sessions and a short quote of your own words, then a report card of the rules already in your context files.

## Your sessions reach only the model, the store, and your pull requests

- **Session text goes to the model** through your agent's CLI, with the login and billing that CLI already uses.
- **Archives and observations go to the store.** The default store is the local directory `~/recall-store`, so nothing leaves the machine; an S3 store is a bucket in your AWS account.
- **Pull requests carry the diff** and the proposals behind it, each with its rule text and one sentence of why, and go to each repo's own remote.
- **The branch pushes to `origin` with your own git credentials, and `gh` opens the pull request with its login.**
  With `recall init --advanced`, a GitHub App's bot does both through [`recall-github-app`](docs/github-app.md) instead.

Redaction of session transcripts and observations is on by default.
Secret-shaped text becomes `[REDACTED:<kind>]` in weekly archives, stored observations, and the text every model call reads, including the observation text and quotes propose sends.
It catches cloud keys, vendor tokens such as GitHub, Slack, Stripe, and npm tokens, private key blocks, credential headers, JWTs, passwords in URLs and command flags, and passwords, secrets, and tokens in assignments.
Redaction matches token shapes, so a secret in any other shape gets through, and your transcripts on disk stay as they are.
`recall config set archive-chats.redact false` turns it off, for an archive that must hold the transcripts byte for byte ([`docs/store.md`](docs/store.md)).

## Each observed session is a paid model call

`recall init` turns on paid model calls on a timer, so its summary prices them before you confirm.
It shows the observe calls for the window you pick now, and a weekly figure at your last 30 days' pace, from the observe model's published price.
The proposing machine adds one propose and one apply model call a week.
On an S3 store, the summary also prices the storage.

## Homebrew installs recall, and `recall init` sets it up

```sh
brew tap micahhausler/recall https://github.com/micahhausler/recall
brew install --cask recall
recall init
```

`recall init` asks a few questions, shows what it will turn on and what it costs, and changes nothing until you confirm.
`recall init --dry-run` prints that summary and changes nothing.

Proposals are commits on a branch, so every context file has to sit in a git checkout.
The summary `recall init` prints names each one that doesn't, with the `git init` that fixes it; observe and report still run, and proposals for that file wait until it is in a checkout.

recall reads Claude Code and Kiro CLI sessions.
Archiving needs only the binary, and observe and propose call `claude` or `kiro-cli` for the model.
Review by pull request needs `gh`, and the timer needs cron or launchd.

`go install github.com/micahhausler/recall/cmd/recall@latest` builds it from source.
Release archives cover macOS and Linux on amd64 and arm64, and `checksums.txt` beside them has each archive's SHA-256.

The skills come with the Claude Code plugin, and run in Claude Code, not the Claude desktop app:

```sh
claude plugin marketplace add micahhausler/recall
claude plugin install recall@recall
```

## You review a proposal by keeping or dropping its commit

`recall proposals` lists each proposal recall sent and what became of it: merged, closed, or pending.
recall sends no other notification.

- **Drop a commit to reject one proposal.** Each proposal is its own commit, and recall checks the merged result, so a dropped proposal counts as rejected.
- **A rejection sticks.** A rejected proposal comes back only reworded, and only on evidence from later sessions.
- **Merge a local branch itself.** A squash or cherry-pick of a local branch reads as a rejection; a pull request can merge any way.

## The questions `recall init` asks decide what recall turns on

Enter takes each default, and `recall init` skips a question a config file already answers.

| Question | What it sets |
| --- | --- |
| Will this machine write proposals? | "Yes, it's my only machine" keeps the store in `~/recall-store`; "yes, and other machines will join" uses an S3 bucket, creating it when none answers; "no, join an existing store" uses another machine's bucket and skips the review and repos questions. |
| How do you want to review proposals? | A local branch in each checkout (`learn.review = "branch"`, the default), or a pull request through `gh` (`"pr"`). |
| Which of these repos may get proposals to their own context files? | `learn.repos`, from the repos your sessions ran in; none is fine. |
| Run automatically? | The timer that runs `recall sync`, every Monday at noon unless `--advanced` picks another schedule. |
| See results now? | Observes the last 7, 30, or 90 days, or every session, then prints the report, or observes nothing with "not now"; on the proposing machine it then asks whether to send the first proposals now or at the next sync. |

`recall init --reconfigure` asks every question again.
`recall init --advanced` then asks what nearly everyone leaves at its default, such as pull requests as a bot, the models, which agents stay on, and the timer's schedule.
[`config.example.toml`](config.example.toml) is what `recall init` writes when Enter takes every default.

## More than one machine shares an S3 store

Each machine's default store is its own directory, so sharing what recall learns needs S3.
On the first machine, answer "yes, and other machines will join": `recall init` asks for an AWS profile that runs recall and one that creates the bucket, creates the bucket, prints the IAM policy each profile needs, and prints the command the other machines run:

```sh
recall init --join s3://<bucket>
```

On the joining machine, `recall init` asks for its run profile.
One machine, the proposing machine, turns everyone's observations into proposals; every other machine only archives and observes its own sessions.
The first machine to set up the store claims that role, and `recall init --claim` moves it to the machine you run it on.
[`docs/store.md`](docs/store.md) has the policies and the store's layout.

## `recall status` shows what is on, and `recall init --reconfigure` turns it off

`recall status` shows what is on, the timer and its last run, the proposing machine, and pending proposals, and prints the command that turns an agent off.
`recall init --reconfigure`, answered no at "Run automatically?", removes the timer.
Recur jobs of your own that already run every step stay on.
A job that runs only some steps turns off with a no while the timer is on, and stays on with a no once the timer is off.
`recall config doctor` checks the setup against the machine and the store, says what broke, and offers the fix, such as reinstalling a timer that went missing.

To uninstall, delete every `[recur.jobs.<name>]` table from your recall config and run `recall recur sync`, which removes every job recall installed, then confirm `recall status` shows none, then:

```sh
claude plugin uninstall recall@recall
brew uninstall --cask recall
rm -r ~/.config/recall ~/.local/state/recall
```

With the kiro harness on, `kiro-cli powers uninstall recall` removes the Kiro power.
A local store is `~/recall-store` unless `store.path` names another directory, and `recall status` prints it, so remove it too; an S3 store's bucket stays until you delete it.
[`docs/github-app.md`](docs/github-app.md) names where `recall-github-app` keeps its own config and key, which uninstalling recall leaves in place.

## The docs cover every command, key, and harness

- [`docs/commands.md`](docs/commands.md): every command, including the ones the timer, skills, and scripts call (`recall --help --all`).
- [`docs/config.md`](docs/config.md): the layered config, extension files, and every key's default; [`config.reference.toml`](config.reference.toml) comments each key.
- [`docs/harnesses.md`](docs/harnesses.md): Claude Code, Kiro CLI, and agents recall has no adapter for, through a known format or an import plugin.
- [`docs/learning.md`](docs/learning.md): the design of the learning loop.
- [`docs/store.md`](docs/store.md): the store's keys, IAM policies, and redaction.
- [`docs/github-app.md`](docs/github-app.md): `recall-github-app`, an optional cask (`brew install --cask recall-github-app`) whose bot opens recall's pull requests so you approve them as yourself.

### Skills drive the binary from inside a session

- [`keep`](skills/keep/SKILL.md): Propose up to three lessons at the end of a session and apply the ones you approve.
- [`recur`](skills/recur/SKILL.md): Change the timer's schedule, and turn off or debug a recurring job.
- [`report-issue`](skills/report-issue/SKILL.md): Draft a GitHub issue on this repo and file it only after you approve the text.

## Inspirations

- [Lamis Mukta, Learning while you sleep: Beyond memory to dreaming](https://www.youtube.com/watch?v=tTcxVv8HHNw): dream over full archived sessions out of band, tool calls included, and propose memory changes with the evidence sessions attached.
- [Kieran Klaassen, compound engineering](https://creatoreconomy.so/p/how-to-make-claude-code-better-every-time-kieran-klaassen): write the lesson down at the end of each cycle so the context files compound.
- [Mitchell Hashimoto, My AI Adoption Journey](https://mitchellh.com/writing/my-ai-adoption-journey): every rule traces to an observed bad agent behavior, so rules are earned by evidence.
- [Teresa Torres on How I AI](https://www.chatprd.ai/how-i-ai/teresa-torres-claude-code-obsdian-task-management): ask at session end what should be documented, the manual form of the learning loop.
- [Boris Cherny, how he uses Claude Code](https://x.com/bcherny/status/2007179832300581177): a CLAUDE.md that is updated from review rather than written once.
- [Shrivu Shankar, How I Use Every Claude Code Feature](https://blog.sshh.io/i/177742847/custom-subagents): CLAUDE.md as guardrails plus pointers, which is why stale paths in context files are worth linting.
- [Garry Tan, gbrain](https://github.com/garrytan/gbrain): thin harness, fat skills, and graduating deterministic rules into scripts.

## License

recall is licensed under the [Apache License 2.0](https://github.com/micahhausler/recall/blob/main/LICENSE).
