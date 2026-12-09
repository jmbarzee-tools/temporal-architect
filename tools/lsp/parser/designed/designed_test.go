package designed

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/execution"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/graph"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/paths"
	"github.com/jmbarzee/temporal-architect/tools/lsp/pipeline"
)

var update = flag.Bool("update", false, "rewrite each case's execution.json")

// TestCases runs each case: the spec's conformance cases, one per rule the
// walk executes, and this package's, one per default or answer. A case is a
// directory holding design.twf, whose first workflow is the root, and
// execution.json, what Of derives from it, along path Case when a path.twfp
// holds one.
func TestCases(t *testing.T) {
	for _, glob := range []string{"../../../spec/conformance/*", "testdata/*"} {
		dirs, _ := filepath.Glob(glob)
		if len(dirs) == 0 {
			t.Fatalf("no cases in %s", glob)
		}
		for _, dir := range dirs {
			t.Run(filepath.Base(dir), func(t *testing.T) {
				p := load(t, dir)
				along, _ := p.Paths.Find("Case")
				x := derive(t, p.AST, p.Graph, roots(p.AST)[0], along)
				got, err := json.MarshalIndent(x, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				got = append(got, '\n')
				path := filepath.Join(dir, "execution.json")
				if *update {
					if err := os.WriteFile(path, got, 0o644); err != nil {
						t.Fatal(err)
					}
				}
				want, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				if !bytes.Equal(got, want) {
					t.Errorf("execution differs from %s; rerun with -update and read the diff\n%s", path, got)
				}
			})
		}
	}
}

// TestReferenceDesigns derives every workflow of the reference designs and
// holds each execution to the contract.
func TestReferenceDesigns(t *testing.T) {
	for _, dir := range []string{"agent-sandbox", "spot-training"} {
		p := load(t, filepath.Join("../../../visualizer/src/tree/designs", dir))
		for _, wf := range roots(p.AST) {
			derive(t, p.AST, p.Graph, wf, nil)
		}
	}
}

func load(t *testing.T, dir string) pipeline.Payload {
	t.Helper()
	p, err := pipeline.Build([]string{dir})
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range p.Diagnostics {
		if d.Severity == "error" {
			t.Fatalf("%s:%d: %s", d.Site.File, d.Site.Line, d.Message)
		}
	}
	return p
}

func roots(file *ast.File) []*ast.WorkflowDef {
	var out []*ast.WorkflowDef
	for _, d := range file.Definitions {
		if wf, ok := d.(*ast.WorkflowDef); ok {
			out = append(out, wf)
		}
	}
	return out
}

func derive(t *testing.T, file *ast.File, g *graph.Graph, root *ast.WorkflowDef, path *paths.Path) *execution.Execution {
	t.Helper()
	x, err := Of(file, g, root, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, err := range execution.Check(x) {
		t.Errorf("%s: %v", root.Name, err)
	}
	return x
}

// TestOf_GivesUp holds a walk that never ends to the bound: two runs whose
// handlers signal each other forever.
func TestOf_GivesUp(t *testing.T) {
	file, _, err := pipeline.ParseSource("pingpong.twf", `workflow A():
	signal Pong():
		signal B.Ping()
			id: "b"

	signal B.Ping()
		id: "b"
	await timer(1h)
	close complete

workflow B():
	id_scheme: "b"
	signal Ping():
		signal A.Pong()
			id: "a"

	await timer(1h)
	close complete
`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Of(file, graph.Extract(file), roots(file)[0], nil); err == nil {
		t.Error("Of = nil error, want one: the walk never ends")
	}
}
