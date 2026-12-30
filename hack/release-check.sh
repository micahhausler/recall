#!/bin/sh
# Refuses a release, run by GoReleaser before building. Usage: release-check.sh vX.Y.Z
set -eu
tag=$1
for manifest in .claude-plugin/plugin.json .codex-plugin/plugin.json plugin.json; do
  want="v$(jq -r .version "$manifest")"
  [ "$tag" = "$want" ] || { echo "tag $tag doesn't match $manifest version $want"; exit 1; }
done
want=$(go mod edit -json | jq -r .Toolchain)
got=$(go env GOVERSION)
[ "$got" = "$want" ] || { echo "building with $got but go.mod pins $want"; exit 1; }
for var in GOFLAGS GOEXPERIMENT; do
  [ -z "$(go env "$var")" ] || { echo "unset $var to release"; exit 1; }
done
[ -n "${RECALL_CODESIGN:-}" ] || { echo "RECALL_CODESIGN must name the command that signs and notarizes a macOS binary"; exit 1; }
