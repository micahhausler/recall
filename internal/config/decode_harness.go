package config

import (
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

func (d *decoder) harnesses(s *Settings) {
	for _, name := range d.c.tableNames("harness") {
		h := HarnessSettings{Enabled: true, Source: DefaultSource(name, d.home)}
		base := "harness." + name
		d.path(base+".source", &h.Source)
		d.str(base+".format", &h.Format)
		if h.Format == FormatEvents && h.Source == "" {
			h.Source = filepath.Join(ImportDir(d.home, name), "sessions")
		}
		d.flag(base+".enabled", &h.Enabled)
		if d.err == nil {
			d.err = d.c.checkFormat(name, h)
		}
		if d.err == nil {
			h.Import, d.err = d.c.importSettings(name, h, d.home)
		}
		if h.Enabled {
			s.Harnesses[name] = h
		}
	}
}

// harnessDefaults fills in what follows the enabled harnesses: the
// default harness when no table declares it and defaultHarnessOn says so,
// the context files, and the loop's runner, skills, trailer, and models.
// The runner defaults to the primary harness; skills and trailer follow a
// known runner a file sets, else the primary harness; the models follow
// the runner's CLI. A runner recall has no defaults for gets the first
// known harness's models.
func (c *Config) harnessDefaults(s *Settings, home string) {
	def := defaultHarness()
	if _, declared := c.Get("harness." + def); !declared && defaultHarnessOn(false, len(s.Harnesses) > 0, home) {
		s.Harnesses[def] = HarnessSettings{Source: DefaultSource(def, home), Enabled: true}
	}
	if _, set := c.Get("learn.targets"); !set {
		// Each enabled harness's own context file.
		s.Learn.Targets = nil
		for _, name := range KnownHarnesses {
			if _, ok := s.Harnesses[name]; ok {
				s.Learn.Targets = append(s.Learn.Targets, DefaultTarget(name, home))
			}
		}
	}
	if _, set := c.Get("keep.targets"); !set {
		s.Keep.Targets = slices.Clone(s.Learn.Targets)
	}
	ifUnset := func(key string, dst *string, def string) {
		if _, set := c.Get(key); !set {
			*dst = def
		}
	}
	// The loop's harness: a known learn.runner a file sets, else the primary harness.
	loop := PrimaryHarness(s.Harnesses)
	ifUnset("learn.runner", &s.Learn.Runner, loop)
	if _, set := c.Get("learn.runner"); set {
		if _, known := defaultsFor(s.Learn.Runner); known {
			loop = s.Learn.Runner
		}
	}
	ifUnset("learn.skills", &s.Learn.Skills, DefaultSkills(loop, home))
	ifUnset("learn.evidence_trailer", &s.Learn.EvidenceTrailer, DefaultTrailer(loop))
	runner, ok := defaultsFor(s.Learn.Runner)
	if !ok {
		runner = harnesses[0]
	}
	ifUnset("learn.observe_model", &s.Learn.ObserveModel, runner.mapModel)
	ifUnset("learn.propose_model", &s.Learn.ProposeModel, runner.reduceModel)
	ifUnset("learn.apply_model", &s.Learn.ApplyModel, runner.applyModel)
}

// importSettings reads harness.<name>.import: a command, required, and a
// timeout, on an events harness only.
func (c *Config) importSettings(name string, h HarnessSettings, home string) (*ImportSettings, error) {
	key := "harness." + name + ".import"
	v, ok := c.Get(key)
	if !ok {
		return nil, nil
	}
	o, _ := c.TableOrigin(key)
	if _, table := v.(map[string]any); !table {
		o, _ = c.Origin(key)
		return nil, fmt.Errorf("%s: %s is a table: [%s] with a command", o, key, key)
	}
	if h.Format != FormatEvents {
		return nil, fmt.Errorf("%s: [%s] needs harness.%s.format = %q; an import writes recall's own events", o, key, name, FormatEvents)
	}
	imp := &ImportSettings{Timeout: DefaultImportTimeout}
	cv, ok := c.Get(key + ".command")
	if !ok {
		return nil, fmt.Errorf("%s: [%s] has no command; set command to the plugin to run, then its arguments", o, key)
	}
	list, ok := cv.([]any)
	if !ok {
		return nil, c.typeErr(key+".command", "an array of strings: the program, then its arguments", cv)
	}
	for i, e := range list {
		s, ok := e.(string)
		if !ok {
			return nil, c.typeErr(key+".command", "an array of strings", e)
		}
		if i == 0 {
			s = ExpandHome(s, home)
		}
		imp.Command = append(imp.Command, s)
	}
	if len(imp.Command) == 0 || imp.Command[0] == "" {
		co, _ := c.Origin(key + ".command")
		return nil, fmt.Errorf("%s: %s.command names no program", co, key)
	}
	if tv, ok := c.Get(key + ".timeout"); ok {
		to, _ := c.Origin(key + ".timeout")
		s, sok := tv.(string)
		d, perr := time.ParseDuration(s)
		if !sok {
			return nil, c.typeErr(key+".timeout", "a duration string like \"10m\"", tv)
		}
		if perr != nil || d <= 0 {
			return nil, fmt.Errorf("%s: %s.timeout %q isn't a positive duration like \"10m\"", to, key, s)
		}
		imp.Timeout = d
	}
	return imp, nil
}

// checkFormat rejects a format on a harness recall knows, a format that
// isn't a known harness or events, a name recall uses as a store prefix of
// its own, and a formatted harness with no source.
func (c *Config) checkFormat(name string, h HarnessSettings) error {
	if h.Format == "" {
		return nil
	}
	key := "harness." + name + ".format"
	o, _ := c.Origin(key)
	if _, known := defaultsFor(name); known {
		return fmt.Errorf("%s: %s is a harness recall knows, so %s can't change its format", o, name, key)
	}
	if _, known := defaultsFor(h.Format); !known && h.Format != FormatEvents {
		return fmt.Errorf("%s: %s is %q; it names the transcript format this harness shares: %s", o, key, h.Format, strings.Join(Formats, ", "))
	}
	if reservedHarness(name) {
		return fmt.Errorf("%s: harness %q is a store prefix recall uses for itself; name it something else", o, name)
	}
	if h.Source == "" {
		return fmt.Errorf("%s: harness %q has a format but no source", o, name)
	}
	return nil
}
