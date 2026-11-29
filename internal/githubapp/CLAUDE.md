# recall-github-app

`internal/githubapp` is everything `recall-github-app` is built from (`docs/github-app.md`).
Nothing outside it and `cmd/recall-github-app` imports it, so `recall` links none of it.

## Packages

- `cli` holds flags and dispatch in `cli.go`, one file per command beside it, and `token.go` supplies only the token to `command.Run`.
  A new flag goes in `flagsFor`, and tests run as `testName`, so a name hardcoded outside `Name` fails them.
- `app` is the App (JWT, installation, token, bot user), with `apptest.Fake`, the in-memory GitHub every test uses.
- `ghapi` is one REST call with its retries.
- `appkey` parses a key and computes GitHub's fingerprint.
- `manifest` is GitHub's manifest flow.
- `keys` turns a `<kind>:<path>` reference into a signer: `file`, `tpm` (only `device_linux.go` touches a real TPM; tests use a simulator), and `ssh-agent` (`agenttest.Fake` is an in-process agent).
- `config` is the per-machine config file.

## Rules

- A token never reaches a log, an error, a test name, or a terminal; `status` proves a token mints without showing one.
  To keep a token out of output, parse the JSON and drop the field, never a regex over the text.
- `token` only reads: it never writes the config or caches a token on disk.
- A key file is never replaced or deleted, except the download `import-key` destroys last; a TPM blob may be the only copy of a key.
- What can't be done twice goes last: ask GitHub everything and check every place a file must go before keeping a key GitHub hands over once or destroying a download; `keep` in `importkey.go` is the one order both commands use.
- Nothing adds a key to an SSH agent; a key in an agent is picked by its fingerprint, and its signature is verified before use.
- No fallback identities, and a token GitHub scoped wider than asked is dropped.
- A POST or DELETE GitHub may have seen is never retried, and the manifest exchange is attempted once.
