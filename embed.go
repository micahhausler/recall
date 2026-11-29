// Package recall carries files from the repository root into the recall
// binary, which go:embed can only reach from a package at the root.
// It embeds plugin.json and skills/keep as the Kiro power recall init
// installs through `kiro-cli powers install`; only cmd/recall imports it.
package recall

import (
	"embed"
	"io/fs"
)

// The power ships only keep; the other skills aren't worth a Kiro install.
//
//go:embed plugin.json skills/keep
var kiroPower embed.FS

// KiroPower is the Kiro power `recall init` installs: plugin.json, the
// Agent Plugins manifest, and skills/<name>/ for each skill it ships.
func KiroPower() fs.FS { return kiroPower }
