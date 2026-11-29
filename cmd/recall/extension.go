package main

import (
	"fmt"
	"os"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/extension"
	"github.com/spf13/cobra"
)

const extensionUsage = `Usage:
  recall extension NAME

Prints the owner's extension files for NAME (a skill name, learn-reduce, or
learn-apply), from extensions.NAME in config, in order. Prints nothing
when none are set. A missing file is warned about on stderr and
skipped; the command always exits 0, so a skill that injects its output
never aborts.
`

func newExtensionCmd() *cobra.Command {
	return &cobra.Command{
		Use:  "extension NAME",
		Long: extensionUsage,
		Args: exactly(1),
		RunE: func(_ *cobra.Command, args []string) error { return exit(cmdExtension(args[0])) },
	}
}

func cmdExtension(name string) int {
	s, err := loadSettings()
	if err != nil {
		// Even a broken config mustn't abort the skill; say why and stop.
		fmt.Fprintf(os.Stderr, "recall: extension %s: %v (skipped)\n", name, err)
		return 0
	}
	fmt.Print(extension.Read(s.Extensions[name], os.Stderr))
	return 0
}

// loadSettings reads the merged config without opening harnesses or the
// store, for commands that only need settings.
func loadSettings() (*config.Settings, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	c, err := loadConfig(config.DefaultBase(home))
	if err != nil {
		return nil, err
	}
	hostname, _ := os.Hostname()
	return c.Settings(home, shortHost(hostname))
}
