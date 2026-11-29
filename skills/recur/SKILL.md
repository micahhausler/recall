---
name: recur
description: Declare, change, turn off, sync, or debug recurring jobs, which recall recur installs into cron on Linux or launchd on macOS from the recur jobs in the recall config. Use when I say "add a cron job", "schedule this", "run this every week", "change when recall runs", or ask whether a scheduled job is installed or why it didn't run.
allowed-tools: Bash(recall extension recur)
---

`recall recur` makes this machine's crontab block or LaunchAgents match the `[recur.jobs.<name>]` tables in the recall config, every `config.d/*.toml` drop-in included.
`recall config show --defaults` lists every `recur` key and the value it has on this machine.

`recall init` sets up the loop: a yes to "Run automatically?" declares the `recall-sync` job, which runs `recall sync` every Monday at noon unless `recall init --advanced` picks another schedule, and installs it.
`recall init --reconfigure` turns it on or off.
A no there keeps my own jobs when they already run every loop step, and turns off a job that runs only some.
This skill changes that job's schedule and manages any other job; it never sets up the loop by hand.
A job that runs one loop step, such as `recall archive` or `recall observe`, duplicates what `recall sync` already runs; when `recall status` names one, turn it off rather than adding another.

**Changing jobs:**

1. **Where.** Shared jobs go in a config file my dotfiles share; jobs for one machine go in a drop-in only it has.
   `recall recur list` shows each job and the file it comes from.
   `recall config set recur.jobs.<name>.schedule '<cron>'` plus `recall config set recur.jobs.<name>.command '<command>'` writes to this machine's local drop-in, `config.d/90-set.local.toml`.
2. **The timer's schedule.** `recall config set recur.jobs.recall-sync.schedule '<cron>'` moves its run.
   For a laptop that sleeps, pick a time it's usually awake; launchd runs a missed job on wake, cron doesn't.
3. **Turn off, don't delete.** `recall config set recur.jobs.<name>.enabled false`, then `recall recur sync`, turns a job off on this machine.
   `recall config` has no unset, so deleting a job means deleting its table from the file that declares it.
   For a file other machines share, show me the table and the file `recall recur list` names, and leave the edit to me.
4. **Check, then sync.** `recall recur check` shows each job as installed and the changes a sync would make.
   Show me that, then run `recall recur sync` and `recall recur check` again; it ends with `up to date`.

**Why a job didn't run:**

1. `recall recur check` says whether the job is installed and matches the config; drift means a sync is due.
2. `recall status` shows each loop step's job and its last run.
3. `recall recur run <name>` runs a job now, with `recur.env` and the job's log, but on top of my shell's environment.
   Unless `recur.env` sets `PATH`, the run keeps my shell's `PATH`, while cron and launchd start from a minimal one.
   Its output is in `~/.local/state/recall/recur/<name>.log`; launchd's own errors are in `<name>.launchd.log` next to it.
4. A job that succeeds under `recall recur run` and fails on schedule is missing a directory on `recur.env`'s `PATH`, most often the harness CLI's.
   `recall config get recur.env` shows it, and `recall config set recur.env '["PATH=<dirs>"]'` replaces the whole list, so repeat its other entries.
   On Linux, `recur.cron_tz` sets the timezone schedules use.

**Imports.** An import (`[harness.<name>.import]`, see `docs/import.md`) needs no job of its own: `recall sync` runs it on the proposing machine, and `recall import <name>` runs it by hand anywhere.
A timer's `PATH` is `recur.env`'s, so a bare-named `import.command` and everything the plugin runs must be on it, or the command names the plugin by path.

Never edit the generated crontab block or the `recall.recur.*.plist` files by hand; change the config and sync.

## Owner additions

The owner's own steps for this skill, from `extensions.recur` in recall config; follow them where they don't conflict with the steps above.

!`recall extension recur`

If the line above still shows the command rather than its output, run `recall extension recur` and follow what it prints.
