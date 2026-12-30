---
name: release
description: Cut a recall release by bumping the three plugin manifests, pushing main, waiting for test and gitleaks, tagging vX.Y.Z, running GoReleaser with signing, and watching the verification. Use when I say "release", "cut a release", "ship vX.Y.Z", or "tag a new version" in the recall repo.
model: sonnet
---

A release is a lightweight tag `vX.Y.Z` on a commit on `main`.
GoReleaser runs here: it refuses a tag that doesn't match `version` in `.claude-plugin/plugin.json`, `.codex-plugin/plugin.json`, and `plugin.json`, signs the macOS binaries with the command `$RECALL_CODESIGN` names, publishes the GitHub release, and commits both Homebrew casks to `Casks/` on `main`.

1. **Start from a clean, current main.**
   Run `git fetch origin --tags`, then confirm the branch is `main`, the tree has no tracked changes, and `HEAD` equals `origin/main`.
   Also confirm `$RECALL_CODESIGN` is set and `goreleaser --version` shows the version `.github/workflows/verify-release.yml` pins.
   Stop and tell me if any of those fails.
2. **Propose the version.**
   Find the last release with `git describe --tags --abbrev=0`, and list what it would ship with `git log --oneline <last>..origin/main`.
   Commits titled "Update the Homebrew cask for ..." are the previous release's own and don't count.
   If nothing else is there, say so and stop.
   While recall is 0.x, propose a minor bump when the range removes or renames a config key, a command, or a flag, or changes what an existing command does by default; propose a patch bump otherwise.
   Show the commit list and the proposed version, and wait for me to confirm or pick another.
3. **Check the removed-key rows.**
   Run `git diff <last>..origin/main -- internal/config/removed.go`.
   Every `removedKeys` row added in that range must carry `since: "X.Y.Z"` for this release.
   Fix any row that names another version, and update the expected message in `internal/config/removed_test.go` to match.
4. **Bump the manifests.**
   Set `version` to `X.Y.Z` in all three manifests, and change nothing else in them.
   `grep -n '"version"' .claude-plugin/plugin.json .codex-plugin/plugin.json plugin.json` must show the same value three times.
5. **Run the checks.**
   Run every command in the Checks section of `CLAUDE.md`, and show me each one with its output.
   Stop on any failure.
6. **Commit and preview.**
   Commit on `main` with the message `Bump the plugin version to X.Y.Z`, plus any `removed.go` fix from step 3 in the same commit.
   Show me the commit's `git show --stat` and wait for my go before pushing.
7. **Push main.**
   Run `git push origin main` with the Bash sandbox off.
8. **Wait for CI on that commit.**
   Run `gh run list --commit <sha>` until the `test` and `gitleaks` runs for the push appear, then `gh run watch <id> --exit-status` on each, in the background.
   On a failure, find the root cause with `gh run view <id> --log-failed`, report it, and stop; don't tag.
9. **Tag and push the tag.**
   Run `git tag vX.Y.Z <sha>` (lightweight, like the earlier tags) on the bump commit, then `git push origin vX.Y.Z` with the Bash sandbox off.
10. **Publish and verify.**
    Run `GITHUB_TOKEN="$(gh auth token)" goreleaser release --clean` with the Bash sandbox off.
    If the signing command needs a secret typed, run it in a terminal pane where I can type it.
    Then watch the `verify-release` run for the tag with `gh run watch <id> --exit-status` in the background.
    On a failure of either, report the root cause and stop; never delete or move a pushed tag or release without my say-so.
11. **Confirm and sync.**
    Run `gh release view vX.Y.Z --json assets -q '.assets[].name'` and confirm it lists `checksums.txt` and a `recall_X.Y.Z_<os>_<arch>.tar.gz` and a `recall-github-app_X.Y.Z_<os>_<arch>.tar.gz` for each of linux and darwin on amd64 and arm64.
    Run `git pull --ff-only origin main` to pick up the cask commits, and confirm `Casks/recall.rb` and `Casks/recall-github-app.rb` name `X.Y.Z`.
    Report the release URL and the asset count, and nothing else.
