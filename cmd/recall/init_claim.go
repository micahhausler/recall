package main

import (
	"context"
	"fmt"
	"os"
	"strconv"

	"github.com/micahhausler/recall/internal/config"
	"github.com/micahhausler/recall/internal/loop"
	"github.com/micahhausler/recall/internal/prompt"
	"github.com/micahhausler/recall/internal/store"
)

// readClaim reads the store's claim, only for an fs store: nothing is
// written before the confirmation, and another store isn't read until after.
func (r *initRun) readClaim() {
	if storeLater(r.env) {
		return
	}
	if st, err := initStore(r.ctx, r.env, true); err != nil {
		r.claimErr = err
	} else if st != nil {
		r.storeClaim, r.claimErr = loop.ReadClaim(r.ctx, st)
	}
}

// recordClaim claims the store for this machine when it proposes: the
// first claim wins, and a rerun on the same host changes nothing.
func (r *initRun) recordClaim() {
	if !r.ch.proposes {
		return
	}
	host := r.env.settings.Host
	if st, _, err := openStore(r.ctx, r.env); err != nil {
		say("warning: couldn't record this host as the store's proposing machine: %s\n", scrubOut(errText(err)))
	} else if err := loop.TakeClaim(r.ctx, st, host); err != nil {
		say("warning: couldn't record this host as the store's proposing machine: %s\n", scrubOut(errText(err)))
	} else if holder, err := loop.ReadClaim(r.ctx, st); err == nil && holder != host {
		say("claim: %s claimed this store first, so %s is its proposing machine and this machine won't propose; "+
			"if %s is gone, `recall init --claim` moves the claim here\n", holder, holder, holder)
		r.ch.proposes = false
	}
}

// initClaim moves the store's claim to this machine once the owner says
// yes. An fs store is read before the yes, and any other kind only after
// it, so --dry-run reads it not at all; with pinHost, host is pinned first.
func initClaim(ctx context.Context, env *archiveEnv, ask *prompt.Prompter, dryRun bool, base string, pinHost bool) int {
	m := &claimMove{ctx: ctx, env: env, host: env.settings.Host, later: storeLater(env)}
	if code, done := m.read(); done {
		return code
	}
	m.describe(pinHost)
	if dryRun {
		fmt.Println("init --claim --dry-run: nothing changed")
		return 0
	}
	return m.confirmAndWrite(ask, base, pinHost)
}

// claimMove is one init --claim: this machine, and the claim it replaces.
type claimMove struct {
	ctx   context.Context
	env   *archiveEnv
	host  string
	later bool
	// claim is the machine that holds the claim, "" for none.
	claim string
}

// read reads an fs store's claim; when done is true init exits with code.
func (m *claimMove) read() (code int, done bool) {
	if m.later {
		return 0, false
	}
	// A missing fs store reads as unclaimed.
	if st, err := initStore(m.ctx, m.env, true); err != nil {
		return fail(err), true
	} else if st != nil {
		if m.claim, err = loop.ReadClaim(m.ctx, st); err != nil {
			return fail(err), true
		}
	}
	if m.claim == m.host {
		say("claim: %s (this machine) is already this store's proposing machine; nothing changed\n", m.host)
		return 0, true
	}
	return 0, false
}

// describe prints what moving the claim changes.
func (m *claimMove) describe(pinHost bool) {
	switch {
	case m.later:
		say("This machine is %s; init reads which machine proposes for %s once you confirm.\n", m.host, storeLabel(m.env.settings, m.env.home))
		say("With the claim here, this machine's timer proposes and runs the configured imports, and any machine that held it stops doing both.\n")
	case m.claim == "":
		say("No machine proposes for this store yet; this machine is %s.\n", m.host)
		say("With the claim here, this machine's timer proposes and runs the configured imports.\n")
	default:
		say("%s is this store's proposing machine; this machine is %s.\n", m.claim, m.host)
		say("With the claim here, this machine's timer proposes and runs the configured imports, and %s stops doing both.\n", m.claim)
	}
	say("Each import remembers what it fetched on the machine that ran it, so the first import here fetches everything again.\n")
	if pinHost {
		say("host is unset, and macOS changes the hostname after a name clash on the network, so init first pins host to %s.\n", m.host)
	}
}

// confirmAndWrite asks, then pins host and writes the claim.
func (m *claimMove) confirmAndWrite(ask *prompt.Prompter, base string, pinHost bool) int {
	host := m.host
	q := fmt.Sprintf("Make %s the proposing machine?", host)
	switch {
	case m.later:
		q = fmt.Sprintf("Make %s the proposing machine, moving the claim from any machine that holds it?", host)
	case m.claim != "":
		q = fmt.Sprintf("Move the claim from %s to %s?", m.claim, host)
	}
	ok, err := ask.Confirm(q, false)
	if err != nil {
		return initAborted(err)
	}
	if !ok {
		fmt.Println("init: nothing changed")
		return 0
	}
	if pinHost {
		if _, err := config.Set(base, "host", strconv.Quote(host)); err != nil {
			return fail(err)
		}
		fmt.Printf("config: host = %q\n", host)
	}
	st, _, err := openStore(m.ctx, m.env)
	if err != nil {
		return fail(err)
	}
	if m.later {
		if m.claim, err = loop.ReadClaim(m.ctx, st); err != nil {
			return fail(err)
		}
		if m.claim == host {
			say("claim: %s (this machine) is already this store's proposing machine\n", host)
			return 0
		}
	}
	if err := loop.MoveClaim(m.ctx, st, host); err != nil {
		return fail(err)
	}
	if m.claim == "" {
		say("claim: %s proposes for this store now\n", host)
	} else {
		say("claim: moved from %s to %s; %s proposes for this store now\n", m.claim, host, host)
	}
	return 0
}

// storeLater: init reads the store only after the confirmation, since
// it isn't a local directory.
func storeLater(env *archiveEnv) bool { return env.settings.Store.Kind != "fs" }

// hostPin is the host key init writes on macOS when no file sets it, so
// the store's keys and claim don't follow a hostname that drifts.
func hostPin(c *config.Config, goos, host string) (config.KV, bool) {
	if _, set := c.Get("host"); set || goos != "darwin" || host == "" {
		return config.KV{}, false
	}
	return config.KV{Key: "host", Value: strconv.Quote(host),
		Why: "name this machine " + host + " in the store: host pins the short hostname, which macOS changes after a name clash on the network"}, true
}

// initStore opens the configured store for init's bookkeeping. In a dry run
// a missing fs store is reported as absent rather than created, so
// --dry-run changes nothing on disk.
func initStore(ctx context.Context, env *archiveEnv, dryRun bool) (store.Store, error) {
	if dryRun && env.settings.Store.Kind == "fs" {
		if _, err := os.Stat(env.settings.Store.Path); os.IsNotExist(err) {
			return nil, nil
		}
	}
	st, _, err := openStore(ctx, env)
	return st, err
}
