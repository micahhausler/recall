package wrap

import "testing"

func TestHelp(t *testing.T) {
	long := "  recall sync [--force]               run each step that's due: imports, archive, observe, propose on the proposing machine\n"
	for _, tc := range []struct {
		name, in string
		width    int
		want     string
	}{
		{"width 0", long, 0, long},
		{"fits", "Usage:\n  recall status    what is on\n", 40, "Usage:\n  recall status    what is on\n"},
		{"row hangs", long, 79,
			"  recall sync [--force]               run each step that's due: imports,\n" +
				"                                      archive, observe, propose on the\n" +
				"                                      proposing machine\n"},
		{"row stacks", long, 59,
			"  recall sync [--force]\n" +
				"        run each step that's due: imports, archive,\n" +
				"        observe, propose on the proposing machine\n"},
		{"long left stacks",
			"  recall archive-chats run [--lookback N] [--dry-run [--offline]]  upload missing weeks\n", 50,
			"  recall archive-chats run [--lookback N]\n" +
				"      [--dry-run [--offline]]\n" +
				"        upload missing weeks\n"},
		{"row continuation reflows",
			"  recall recur check        change nothing; list each job as installed and what\n" +
				"                            a sync would change; exit 1 on drift\n", 60,
			"  recall recur check        change nothing; list each job as\n" +
				"                            installed and what a sync would\n" +
				"                            change; exit 1 on drift\n"},
		{"paragraph reflows",
			"Checks each setting against this machine and the store, says what is\n" +
				"broken and why, and prints the fix.\n", 50,
			"Checks each setting against this machine and the\n" +
				"store, says what is broken and why, and prints the\n" +
				"fix.\n"},
		{"sentence end keeps its line",
			"Run 'recall <command> -h' for a command's flags, and the release tag.\n" +
				"Run 'recall --help --all' to also list more.\n", 50,
			"Run 'recall <command> -h' for a command's flags,\n" +
				"and the release tag.\n" +
				"Run 'recall --help --all' to also list more.\n"},
		{"indent 2 rows never join",
			"  --yes       apply each fix without asking, and every one of them\n" +
				"  --dry-run   print the findings\n", 50,
			"  --yes       apply each fix without asking, and\n" +
				"              every one of them\n" +
				"  --dry-run   print the findings\n"},
		{"flag line never joins",
			"        observe new sessions with learn.observe_model; cached in the store\n" +
				"        --idle skips a session\n", 50,
			"        observe new sessions with\n" +
				"        learn.observe_model; cached in the store\n" +
				"        --idle skips a session\n"},
		{"synopsis hangs past its indent",
			"  recall observe [--since 30d|all] [--limit N] [--idle 6h] [--archives] [--dry-run]\n", 50,
			"  recall observe [--since 30d|all] [--limit N]\n" +
				"      [--idle 6h] [--archives] [--dry-run]\n"},
		{"backticks stay whole",
			"`recall archive-chats run` and `build` are the old names for `recall archive build`\n", 50,
			"`recall archive-chats run` and `build` are the old\n" +
				"names for `recall archive build`\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Help(tc.in, tc.width); got != tc.want {
				t.Errorf("Help(%d) =\n%s\nwant\n%s", tc.width, got, tc.want)
			}
		})
	}
}
