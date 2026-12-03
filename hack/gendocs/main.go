// Command gendocs renders docs/config.md from its template and the config
// schema's defaults, and docs/store.md from its template and docs/policies.
// TestDocsAreGenerated fails when a checked-in file differs. Prose lives
// only in the templates.
//
// `go generate ./hack/gendocs` rewrites docs/policies/ from
// internal/store/s3setup's policy builders, docs/commands.md from cmd/recall's
// command tree, then both docs; internal/store/s3setup's TestPolicyFiles and
// cmd/recall's TestCommandsDoc fail when a file differs. GoReleaser doesn't
// ship it.
package main

//go:generate go test ../../internal/store/s3setup -run TestPolicyFiles -update
//go:generate go test ../../cmd/recall -run TestCommandsDoc -update
//go:generate go run . -root ../..

import (
	"bytes"
	_ "embed"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/micahhausler/recall/internal/config"
)

var (
	//go:embed config.md.tmpl
	configTmpl string
	//go:embed store.md.tmpl
	storeTmpl string
)

// Placeholders the generated docs show for this machine.
const (
	docHome = "/home/you"
	docHost = "laptop-a"
)

func main() {
	root := flag.String("root", ".", "the repo root")
	flag.Parse()
	docs, err := render(*root)
	if err != nil {
		fmt.Fprintf(os.Stderr, "gendocs: %v\n", err)
		os.Exit(1)
	}
	for name, text := range docs {
		if err := os.WriteFile(filepath.Join(*root, name), text, 0o644); err != nil {
			fmt.Fprintf(os.Stderr, "gendocs: %v\n", err)
			os.Exit(1)
		}
	}
}

// render is every generated file, by its path under root.
func render(root string) (map[string][]byte, error) {
	keys, err := config.Defaults(nil, docHome, docHost)
	if err != nil {
		return nil, err
	}
	cfg, err := execute(configTmpl, struct {
		Keys        []config.Default
		Host, Unset string
	}{keys, docHost, config.Unset})
	if err != nil {
		return nil, err
	}
	pol := map[string]string{}
	for _, name := range []string{"setup", "run", "https-only"} {
		data, err := os.ReadFile(filepath.Join(root, "docs", "policies", name+".json"))
		if err != nil {
			return nil, err
		}
		pol[name] = strings.TrimRight(string(data), "\n")
	}
	st, err := execute(storeTmpl, struct{ Setup, Run, HTTPSOnly string }{pol["setup"], pol["run"], pol["https-only"]})
	if err != nil {
		return nil, err
	}
	return map[string][]byte{
		filepath.Join("docs", "config.md"): cfg,
		filepath.Join("docs", "store.md"):  st,
	}, nil
}

var funcs = template.FuncMap{
	"cell": func(s string) string { return strings.ReplaceAll(s, "|", `\|`) },
}

func execute(text string, data any) ([]byte, error) {
	t, err := template.New("doc").Funcs(funcs).Parse(text)
	if err != nil {
		return nil, err
	}
	var b bytes.Buffer
	if err := t.Execute(&b, data); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}
