# recall

One Go binary, `recall`, that archives coding-agent transcripts and learns from them.
The README covers the visible commands; `docs/commands.md` covers the rest, and `docs/` holds the designs.

## Nothing personal, ever

This repo is public.
Never add anything about a specific person: names, handles, emails, hostnames, account IDs, ARNs, internal URLs, or employers.
Personal values belong in `~/.config/recall/`, never here.
Examples and tests use placeholders like `you`, `example.com`, and `laptop-a`.

## Layout

Each package's Go doc comment says what it holds; this map covers what code can't show.

- `cmd/recall/main.go`: flag parsing and subcommand dispatch only; logic lives in `internal/`.
- `internal/loop`: the learning loop's steps that have moved out of `cmd/recall`; they report typed events and never print, and `cmd/recall/events_print.go` prints them.
- `api/`: the only packages outside `internal/`, and code other people wrote calls them: `credentials/v1`, `events/v1`, and `imports/v1`, each with its types and, for the first and last, a `command` package for the other side of the contract.
  Add optional JSON fields, new event kinds, and exported names; never rename or remove one.
  Nothing recall's binary is built from imports a `command` package, and nothing about where a token comes from, or about any host or provider, goes in `api/credentials/v1/command`.
- A new harness is a constant and an entry in `internal/config/harness.go`, plus an adapter in `internal/harness/<name>` listed in `internal/harness/adapters` and a runner in `internal/model/<name>` listed in `internal/model/runners`, both under that constant.
- `cmd/recall-github-app` and `internal/githubapp`: the optional GitHub App credential command; `recall` links none of `internal/githubapp` (see its `CLAUDE.md`).
- `hooks/hooks.json`: the plugin's SessionStart hook, for Claude Code and Codex, `recall hook session-start`, which only reads the repo note for the session's repo (`learn.repo_notes`) and never calls a model or the store.
- `plugin.json` is the Agent Plugins manifest, which installs the same skills as a Kiro power; `.claude-plugin/plugin.json` is Claude Code's, and `.codex-plugin/plugin.json` is Codex's, which loads `skills/` and `hooks/hooks.json` from the plugin root.
- `skills/<name>/SKILL.md`: a skill for each thing a person asks for from inside a session (`keep`, `recur`, `report-issue`), each ending in the "Owner additions" block that loads `recall extension <name>`; the timer runs the rest, so they get no skill.
  Kiro rejects a skill whose frontmatter isn't strict YAML, so a skill the power ships quotes any value that holds `: `.

## Rules

- Standard library first.
  Allowed dependencies: `pelletier/go-toml/v2`, AWS SDK for Go v2, `klauspost/compress/zstd`, any `github.com/micahhausler/` module, `spf13/cobra` and `spf13/pflag` (one command tree drives dispatch, both help tiers, and `docs/commands.md`), any `golang.org/x/` package, `google/go-tpm` and `google/go-tpm-tools` (`internal/githubapp` only), and their dependencies.
  Anything else needs a written reason.
- Every pluggable part is a Go interface with a small registry keyed by the config name, and an in-memory fake in its package.
  Don't add an interface with only one plausible implementation.
- Skills read and write config through `recall config get|set`, never by parsing TOML.
- No test calls a model, AWS, or GitHub, or touches the real crontab, LaunchAgents, `$HOME`, a real TPM, or a real SSH agent; tests use fakes, simulators, and temp dirs.
  The opt-in exceptions are `TestRealDevice`, which runs only with `RECALL_TPM_TEST=1`, and `TestRealAgent`, which runs only with `RECALL_AGENT_TEST` and `RECALL_AGENT_PEM` set; `TestOpenSSHAgentSignsRS256` starts its own throwaway `ssh-agent` and never talks to yours.
- Removing or renaming a key means adding a row for it to `removedKeys` in `internal/config/removed.go`, with `since`, the release that will ship the removal or rename (the version a pending manifest bump names, or the next version when the manifests still name the last release), and the text that replaces it; a key the schema doesn't know warns and is ignored.
  A config key never changes between a value and a table; a new shape takes a new key name.
  The other config key rules, and what `config.reference.toml` and `config.example.toml` hold, are in `internal/config/CLAUDE.md`.
- A command meant for people goes in `recall --help`, and a command called by the timer, skills, hooks, or scripts goes in `recall --help --all`.
  Leaving a command out of `--help` removes it from the README and top-level help, never from the binary, and a hidden command stays callable across releases.
- User-facing text says observe, propose, proposals, and "the proposing machine"; map, reduce, and reducer are design-doc and code terms.
- Memory management and nothing else: a feature that isn't about capturing, archiving, or learning from sessions belongs elsewhere.
  Enforcing the owner's style preferences, for example, is out of scope even when a script could.
  The rule's scope is the `recall` binary: `recall-github-app` is an optional companion, a separate binary and cask for anyone who wants a bot to open recall's pull requests.

## Writing

- In Markdown, put one sentence per line.
- Use American spelling: judgment, behavior, color.
- State claims plainly, without hedges.

## Releasing

A release is a tag `vX.Y.Z` on main; a maintainer runs GoReleaser on it, which signs through `$RECALL_CODESIGN`, publishes, and updates the Homebrew cask.
`hack/release-check.sh` refuses a tag that doesn't match `version` in `.claude-plugin/plugin.json`, `.codex-plugin/plugin.json`, and `plugin.json`, so bump all three in the same change and tag the commit that carries it.
Order: bump the three plugin manifests, push main, wait for test and gitleaks to pass, then tag that commit, push the tag, and run GoReleaser (see CONTRIBUTING.md).

## Checks

Run these before saying a change is done; CI runs all but the last two:

```sh
go vet ./...
go test ./...
CGO_ENABLED=0 go build ./...   # releases build without cgo; only the TPM simulator tests use it
gofmt -l .        # must print nothing
gitleaks dir . --redact
claude plugin validate .
claude plugin validate .claude-plugin/marketplace.json
go generate ./... && git status --short   # must print nothing
go mod tidy -diff
```
