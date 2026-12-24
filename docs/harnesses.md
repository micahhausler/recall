# Harnesses: the coding agents recall reads

A harness is a coding agent whose transcripts recall reads.
recall has adapters for Claude Code, OpenAI's Codex CLI, Kiro CLI, and Google Antigravity CLI, and reads any other agent through one of their formats or through recall's own normalized events.

## Claude Code, Codex CLI, Kiro CLI, and Antigravity CLI have adapters

| Harness | Transcripts | Context files | Runner |
| --- | --- | --- | --- |
| `claude` (enabled when `~/.claude/projects` exists) | `~/.claude/projects` | `~/.claude/CLAUDE.md` and its `@` imports | `claude -p` |
| `codex` | `~/.codex/sessions` | `~/.codex/AGENTS.md`, or `~/.codex/AGENTS.override.md` in its place | `codex exec` |
| `kiro` | `~/.kiro/sessions`, both the v2 and v3 engine layouts | `~/.kiro/steering/**/*.md`, including `AGENTS.md`, and the Markdown files they link | `kiro-cli chat --no-interactive` |
| `agy` | `~/.gemini/antigravity-cli/brain` | `~/.gemini/GEMINI.md`, `~/.gemini/AGENTS.md`, `~/.gemini/config/{GEMINI,AGENTS}.md`, `~/.gemini/config/rules/*.md`, and their `@[label](path)` includes | `agy --input-format stream-json --output-format stream-json` |

- `recall init --advanced` asks which agents stay on, and `recall config set harness.kiro.enabled true` turns Kiro on.
- `recall init` asks which agent runs recall's prompts when more than one is enabled, lists them in the order of the table above, and writes the answer to `learn.runner`.
- Only an agent whose CLI is on PATH can be the runner: init offers no other, and replaces a configured `learn.runner` whose CLI is missing when another enabled agent's CLI is on PATH.
- The runner is the agent recall uses: observe, propose, and apply call its CLI, graduated skills land in its skills directory, and its trailer marks the pull requests evidence counts; every other enabled agent is only archived and observed, and recall never starts its CLI.
- A `learn.runner` a synced file sets holds on every machine, and `recall init --reconfigure` asks again and writes this machine's answer to `config.d/90-set.local.toml`, which outranks it.
- The kiro runner gets no tools and applies in [text mode](learning.md#apply-one-worktree-per-repo-and-no-live-file): it returns each changed file whole, and recall writes only the paths it listed.
- With the kiro harness on, `recall init` installs the `keep` skill into Kiro CLI as a power, from files built into the binary, and rerunning it after an upgrade replaces the installed power.
- The Kiro IDE imports the repository as a power from its GitHub URL.

### Codex CLI

- `recall init` on a machine with `~/.codex/sessions` enables Codex, and `recall config set harness.codex.enabled true` enables it by hand.
- Proposals target `~/.codex/AGENTS.override.md` when it has text in it, since Codex then loads only it, and `~/.codex/AGENTS.md` otherwise.
- The codex runner applies in [text mode](learning.md#apply-one-worktree-per-repo-and-no-live-file), as the kiro runner does.
- The plugin carries the skills and the session-start hook for Codex: `codex plugin marketplace add micahhausler/recall && codex plugin add recall@recall` installs it, and `/hooks` in Codex trusts the hook, which Codex skips until it is trusted.
  recall never writes that trust into Codex's config.
- Codex has no flag that removes every tool, so the runner confines a run three ways: the read-only sandbox (no writes, no network), each of the `shell_tool`, `hooks`, `apps`, `plugins`, `multi_agent`, `browser_use`, `computer_use`, `image_generation`, and `memories` features that `codex features list` names turned off with `--disable`, and every MCP server in the owner's config, as `codex mcp list --disable plugins` names them, turned off with `-c`.
  A run whose feature or server list can't be read, or whose features don't include `shell_tool` at a stage other than `removed`, fails rather than run with them on.
  Codex's `apply_patch` tool, which the sandbox refuses, stays listed.
- A run is `--ephemeral` with `history.persistence = "none"`, so it writes no rollout and no prompt history, and with hooks off the owner's session hooks stay out of it.
- Codex reports usage in tokens only, so recall records input and output tokens and no cost.
  Codex doesn't report a price, whether it bills through a ChatGPT plan or an API key, so a cost estimate for `recall observe` calls through it shows input tokens without a dollar amount.
- Codex's own memory isn't read: it is off by default, and its files aren't modeled.
- A skill shows up as a command that reads its `SKILL.md`, since Codex has no skill tool; the first plain read of it in a session, such as `cat` or `sed -n`, counts as invoking the skill.
- `recall skills` lists Codex's system skills, the ones in `~/.codex/skills/.system`, only when a session invoked one, and never flags one for retirement.
  With Codex as the runner it lists the skills Codex's app server reports outside the `system` scope and keeps the system skills' names taken; otherwise it lists the skills in `~/.codex/skills` and `~/.agents/skills`, and leaves out plugin skills.

### Antigravity CLI

- `recall init` on a machine with `~/.gemini/antigravity-cli/brain` enables Antigravity, and `recall config set harness.agy.enabled true` enables it by hand.
- Proposals target `~/.gemini/GEMINI.md` by default, and `recall` reads global rules from `~/.gemini/GEMINI.md`, `~/.gemini/AGENTS.md`, `~/.gemini/config/GEMINI.md`, `~/.gemini/config/AGENTS.md`, `~/.gemini/config/rules/*.md`, and their `@[label](path)` includes.
- Weekly archives include each modified session's `transcript_full.jsonl` (or `transcript.jsonl`), subagent descriptors under `.system_generated/subagents/*.json`, and a filtered `cache/conversation_metadata.json` carrying only the archived week's conversation IDs and workspace URIs so archive reads on other machines recover working directories without archiving titles, previews, other weeks, or credentials.
- The `agy` runner applies in [text mode](learning.md#apply-one-worktree-per-repo-and-no-live-file), as the codex and kiro runners do.
- Each headless `agy` run starts in its own empty scratch directory containing the `recall-headless` custom agent (`tools: []`, `inheritMcp: false`, `excludeDefaultComponents: true`, `commandExecutionPolicy: off`) paired with `--no-server`, `--disable-slash-commands`, and `--settings` deny rules across every permission namespace.
  With `inheritMcp: false`, MCP tools (`call_mcp_tool`, `list_resources`, `read_resource`) are removed from the model's tool schema, leaving only `manage_task` declared.
  `search_web` has no permission deny namespace in Antigravity, so `tools: []` is its guard.
  Global user hooks still run during headless `agy` calls (with `RECALL_HOOK=1` in the environment so recall's own hooks can skip).
- `agy` persists every headless run on disk, so the runner deletes only its own conversation via `agy conversations clean --yes <id>` and removes `~/.gemini/antigravity-cli/brain/<id>` before returning.
  Each run also leaves a `<scratch-dir> -> <id>` entry in `cache/last_conversations.json`, so each run uses its own scratch directory rather than sharing one across concurrent workers.
- Antigravity reports usage in tokens only and doesn't report a price, so cost estimates for `recall observe` show input tokens without a dollar amount.
- When `learn.runner = "agy"`, `recall skills` queries `agy --no-server -p /help` and `-p /skills` with zero model calls, excluding built-in skills under `~/.gemini/antigravity-cli/builtin/skills` from the owner skill list while keeping their names in commands; otherwise it scans `~/.gemini/config/skills`, `~/.agents/skills`, `~/.gemini/antigravity-cli/skills`, and `~/.gemini/skills`.
- `agy plugin install https://github.com/micahhausler/recall` installs recall's skills (`keep`, `recur`, `report-issue`) into Antigravity via `plugin.json`.
  recall installs no session-start hook for Antigravity, so Antigravity does not load `learn.repo_notes`.
- Antigravity App (`~/.gemini/antigravity/brain`) and Antigravity IDE (`~/.gemini/antigravity-ide/brain`) sessions can be archived and observed by declaring a custom harness table with `format = "agy"` and the matching `source`.

## Claude Code is enabled when its transcripts directory exists

`harness.claude` is enabled with no `[harness.claude]` table when `~/.claude/projects` exists on this machine, or when no other harness is enabled.

- `harness.claude.enabled`, set in any file, wins either way, and a `[harness.claude]` table with no `enabled`, such as one that only sets `source`, enables it.
- The directory decides, not the `claude` CLI on `PATH`: the timer's `PATH` differs from a shell's, and archiving needs only the transcripts.
- A config synced to every machine enables Claude Code only where its sessions are, with no per-host file.
- With only Kiro enabled, the loop's defaults follow Kiro: `learn.runner` is `kiro`, the target is `~/.kiro/steering/AGENTS.md`, and graduated skills land in `~/.kiro/skills`.

### `recall init` pins the runner when the primary harness isn't Claude Code

When the primary harness at init isn't Claude Code and its CLI is on PATH, `recall init` writes `learn.runner` into the machine's drop-in, so the runner stays the one the owner chose at init.
With more than one agent enabled, init asks which one runs recall's prompts instead of pinning.
Claude Code's first session creates `~/.claude/projects`, and from the next run on Claude Code is enabled beside the other harness, and its sessions are archived and observed.
`learn.skills` and `learn.evidence_trailer` follow the pinned runner.
Claude Code used once and removed leaves `~/.claude/projects` behind, so it stays enabled until `harness.claude.enabled = false` turns it off.

## A harness recall has no adapter for reads through a known format

A `[harness.<name>]` table recall doesn't know by name is a harness of its own, read through a `format` recall does know.
recall archives and observes its sessions under its own name, and gives it no `learn.targets` entry and no runner.

## A harness run from another home reads a known harness's format

A harness CLI run with its home somewhere else, such as Claude Code under `CLAUDE_CONFIG_DIR` or an app that runs a harness CLI with its own config directory, sets `format` to the known harness whose transcripts it writes:

```toml
[harness.claude-work]
format = "claude"
source = "~/.claude-work/projects"
```

## The events format reads recall's own normalized events

`format = "events"` reads files of recall's normalized events ([events.md](events.md)), one session per `<id>.jsonl` directly in `source`:

```toml
[harness.chat]
format = "events"
```

- Its `source` defaults to `~/.local/state/recall/import/<name>/sessions`.
- Its sessions ran on another machine, so observe never looks their paths up here, and it has no context files, skills, or native memory.
- A harness name is a store prefix, so `analysis`, `hits`, `reviews`, `ledger`, `learn`, and any name starting `evidence-` are refused.

## An import plugin fetches sessions from systems recall can't read in place

An import plugin is a program that fetches chat history from somewhere recall has no adapter for, such as an internal agent platform or a product's data export, and writes it as recall's normalized events.
recall runs the plugin, validates and redacts what it wrote, and stores each session under the events harness's `source`, where it is archived and observed like any other harness's.
[import.md](import.md) is the contract a plugin follows, and [`examples/import-example`](../examples/import-example) is a plugin built on it.

```toml
[harness.chat]
format = "events"

[harness.chat.import]
command = ["chat-history", "--workspace", "all"]
timeout = "10m"
```

- `import.command` is required: the program, then its arguments, run without a shell. A bare name is looked up on `PATH`, a path runs that file, and a leading `~` expands.
- `import.timeout` bounds one run, 10 minutes by default.
- `recall import chat` runs one import, and `recall import` runs every enabled one. `--full` asks for everything, `--replace` accepts a stored session's shorter copy, and `--dry-run` reports what would change and stores nothing.
- A failed plugin run stores nothing, and the next run asks from the same point. A session file that fails a check is rejected on its own.
- Imported text and tool input are always redacted, whatever `archive-chats.redact` says.

## An import runs on one machine

- `import.command` belongs in that machine's config drop-in, and the `format` line in config every machine reads, since the proposing machine reads only the harnesses its own config declares.
- `recall sync` runs every import on the proposing machine, and skips them on every other machine, so a config shared across machines imports each source once.
- `recall import <name>` runs one import by hand on any machine whose config names its command, and that machine's next sync archives and observes what it stored.
- On a timer, a bare-named plugin must be on `recur.env`'s `PATH`.
- A plugin that reads a file the owner downloads finds nothing new until the next download.
- Two machines importing one source count each session twice, so `recall import` warns when another host has archived the same harness recently.
