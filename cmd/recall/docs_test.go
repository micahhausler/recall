package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"text/template"
)

// docCommand is one top-level command as docs/commands.md shows it.
type docCommand struct {
	Name    string
	Visible bool
	Lines   []docLine
	// Usage is `recall <name> -h`.
	Usage string
}

type docLine struct{ Usage, Help string }

var docFuncs = template.FuncMap{
	"cell": func(s string) string { return strings.ReplaceAll(s, "|", `\|`) },
	"names": func(cmds []docCommand) string {
		var out []string
		for _, c := range cmds {
			out = append(out, "`"+c.Name+"`")
		}
		if n := len(out); n > 2 {
			out[n-1] = "and " + out[n-1]
			return strings.Join(out, ", ")
		}
		return strings.Join(out, " and ")
	},
}

// docs/commands.md is the command tree through its template; -update
// rewrites it.
func TestCommandsDoc(t *testing.T) {
	var all, people []docCommand
	for _, c := range newRoot().Commands() {
		rows, ok := helpRows(c.Name())
		if !ok {
			continue
		}
		d := docCommand{Name: c.Name(), Visible: !c.Hidden, Usage: strings.TrimRight(helpText(c), "\n")}
		for _, r := range rows {
			d.Lines = append(d.Lines, docLine{r[0], r[1]})
		}
		all = append(all, d)
		if d.Visible {
			people = append(people, d)
		}
	}
	text, err := os.ReadFile(filepath.Join("testdata", "commands.md.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	tmpl, err := template.New("commands.md").Funcs(docFuncs).Parse(string(text))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := tmpl.Execute(&b, struct{ Commands, People []docCommand }{all, people}); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join("..", "..", "docs", "commands.md")
	if *updateGolden {
		if err := os.WriteFile(path, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, b.Bytes()) {
		t.Error("docs/commands.md differs from the command tree; run `go generate ./hack/gendocs`")
	}
}
