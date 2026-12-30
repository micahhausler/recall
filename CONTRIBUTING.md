# Contributing

recall is one Go binary plus the Claude Code skills that drive it.
Bug reports, fixes, and new harness adapters are all welcome.

## What belongs in recall

recall captures agent sessions, archives them, and learns from them.
A feature that isn't about what your agent should remember belongs in another project.
For anything larger than a bug fix, open an issue first so the design is agreed before you write the code.

## Build and test

You need a current stable Go.
Nothing else is required to build or to run the tests.

```bash
git clone https://github.com/micahhausler/recall
cd recall
go build ./cmd/recall
go test ./...
```

Run the checks below before you push; CI runs all but the last two.
The `gitleaks` and `claude plugin validate` lines need gitleaks and the Claude Code CLI installed.

```bash
go vet ./...
go test ./...
CGO_ENABLED=0 go build ./...  # releases build without cgo
gofmt -l .                  # must print nothing
gitleaks dir . --redact
claude plugin validate .
claude plugin validate .claude-plugin/marketplace.json
go generate ./... && git status --short   # must print nothing
go mod tidy -diff
```

## Layout

- `cmd/recall/`: the single binary.
- `internal/`: the packages behind each subcommand.
- `skills/`: Claude Code skills for what a person asks for from inside a session.
- `docs/`: design docs, including the [events schema](docs/events.md), the [learning loop design](docs/learning.md), and the [store's keys and IAM permissions](docs/store.md).
- `api/`: the public contracts, the only packages another project can import: `credentials/v1` for credential commands, `events/v1` for the event schema, and `imports/v1` for import plugins, with a `command` package beside the credential and import types for the other side of each contract.
- `hooks/hooks.json`: the plugin's session-start hook.
- `config.reference.toml`: the reference, every config key commented out with its default or a marked example, decisions first and "Advanced" last; `config.example.toml`: only what `recall init` writes, with the runner and its models commented out at their defaults.
  `internal/config/examples_test.go` holds both to the schema and to `Fresh`.
- `hack/gendocs`: renders `docs/config.md` and `docs/store.md`, and runs `cmd/recall`'s `TestCommandsDoc`, which renders `docs/commands.md` from the command tree and `cmd/recall/testdata/commands.md.tmpl`; edit a template, then run `go generate ./hack/gendocs`.
- `hack/prices`: refreshes the model price table, `internal/config/prices.json`, which a person may also edit by hand, `checked` date included.
  No pricing API returns prices, so the table names each provider's public pricing page and the date it was checked.
  When prices change, `go run ./hack/prices` sends that page and the current table through the configured runner, writes the file only when the answer passes the table's checks, and prints the diff.
  The checks keep each provider's source and every model, leave a provider with no source untouched, date the table today, and refuse a new model without `-new-models` or a price that moves more than tenfold either way.
  `go test ./internal/config` fails while any harness's default model lacks a price, except Codex's, since Codex doesn't report a price.
- `hack/diagrams.py`: redraws the learning-loop diagram in `docs/img/`; run `python3 hack/diagrams.py`.
  It needs `rsvg-convert` and the Inter and JetBrains Mono fonts: `brew install librsvg font-inter font-jetbrains-mono` on macOS, or `sudo apt-get install librsvg2-bin fonts-inter fonts-jetbrains-mono` on Debian and Ubuntu.

## Conventions

- **Logic lives in `internal/`.** `cmd/recall/main.go` only parses flags and dispatches subcommands.
- **Standard library first.** A new dependency needs a written reason in the pull request.
- **Pluggable parts are interfaces with a fake.** A harness, store, evidence source, or publisher is a Go interface with a small registry keyed by its config name and an in-memory fake in the same package. Don't add an interface that has only one plausible implementation.
- **Tests stay off the network and out of your home directory.** They never call a model or AWS, and never touch the real crontab, LaunchAgents, or `$HOME`. Use the fakes and temp dirs.
- **A new config key needs a reason.** Say in the pull request why a constant or a derived value won't do. Every key is in the schema and in `config.reference.toml`: a decision most owners make gets a comment of at most three lines, and everything else goes under "Advanced" with one line. The README names a key only when a new owner must choose its value in the first week. Mechanics belong in `docs/`, never in a config comment.
- **Skills go through the binary.** A skill reads and writes config with `recall config get` and `recall config set`, never by parsing TOML.
- **The public contracts only grow.** `api/credentials/v1`, `api/events/v1`, and `api/imports/v1` are public: add optional fields, new event kinds, and exported names, and never rename or remove one.

## Common changes

- **A harness adapter.** Implement `harness.Harness` in a new `internal/harness/<name>` package and list its `New` in `internal/harness/adapters` under its config name. It must emit the schema in `docs/events.md`, and nothing downstream should need to change. Test it against fixture transcripts in a temp dir, then add it to the harness table in `docs/harnesses.md` and `config.reference.toml`.
- **An evidence source.** Add it in `internal/evidence` beside `github`. It is turned on by name in `learn.evidence`.
- **A store backend.** Implement the interface in `internal/store` beside `fs` and `s3`, and say in `docs/store.md` what permissions it needs.
- **A skill.** Each skill is `skills/<name>/SKILL.md` and ends with an "Owner additions" block. Run `claude plugin validate .` after changing one.
- **The learning loop.** Read `docs/learning.md` first. A change to what the loop does updates that doc in the same pull request.

## Keep personal details out of the repo

This is a public repo for a tool that reads private transcripts.
Never commit a real name, handle, email, hostname, account ID, ARN, internal URL, or employer.
Use placeholders such as `you`, `example.com`, and `laptop-a` in examples and tests.
Don't paste a real session transcript into a test fixture or an issue; write a minimal one by hand.
`gitleaks` runs in CI and fails a change that carries a secret.

## Writing docs

- Put one sentence per line in Markdown, so a diff shows the sentence that changed.
- Use American spelling.
- State claims plainly, without hedges.
- The docs in `docs/` describe what is built. Change them in the same pull request as the behavior.

## Pull requests

- Keep each pull request to one change, with its tests.
- Say what changed and why in the description, and link the issue when there is one.
- Make sure the checks under Build and test pass.
- Contributions are licensed under Apache 2.0, the project's license.

## Report a bug or a vulnerability

For a bug, open an issue with your recall version, OS, harness, the command you ran, and its output. Redact anything that came from a transcript first.

For a vulnerability, don't open a public issue. Report it privately through the repository's Security tab.

## Releasing

A release is a `vX.Y.Z` tag on `main`. A maintainer runs GoReleaser, which signs and notarizes the macOS binaries, publishes the GitHub release, and updates the Homebrew casks. It rejects a tag that doesn't match `version` in `.claude-plugin/plugin.json`, `.codex-plugin/plugin.json`, and `plugin.json`. The verify-release workflow then rebuilds the tag and compares it with what was published.

1. Bump `version` in `.claude-plugin/plugin.json`, `.codex-plugin/plugin.json`, and `plugin.json`, and push `main`.
2. Wait for the test and gitleaks checks to pass.
3. Tag that commit and push the tag.
4. Set `RECALL_CODESIGN` to a command that signs and notarizes the macOS binary it is given.
5. Run `GITHUB_TOKEN="$(gh auth token)" goreleaser release --clean` on the tag, with the GoReleaser version the verify-release workflow pins.
