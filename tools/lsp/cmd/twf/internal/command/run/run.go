// Package run implements `twf run` — derive a workflow's execution from the
// design.
package run

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"

	"github.com/jmbarzee/temporal-architect/tools/lsp/cmd/twf/internal/cmdutil"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/designed"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/execution"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/paths"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/resolver"
	"github.com/jmbarzee/temporal-architect/tools/lsp/pipeline"
	"github.com/spf13/cobra"
)

// New builds the `run` command.
func New() *cobra.Command {
	var path string
	cmd := cmdutil.Silence(&cobra.Command{
		Use:   "run <Workflow> [--path pkg.Path] <file|dir...>",
		Short: "Derive a workflow's execution from the design, unaided or along a named path",
		Long: `Derive the execution of one workflow, and of every run it reaches, from the
design, and print the payload (ast, parserGraph, diagnostics) with its
execution filled. <Workflow> is Name, or pkg.Name where names collide.

--path names a path from the inputs' .twfp files (spec 16), Name or pkg.Name;
the choices it answers are taken as it says. The spec decides what it states.
Every other choice the design leaves to input, and every order it has no time
for, takes a default:
  - an if is not taken; a switch takes its else
  - a loop runs one pass, then leaves along its condition or its first break;
    a for: with neither holds its run there
  - among await one cases the spec leaves tied, the first listed wins, whatever
    its kind: outside input arrives only for that case, and an inline call case
    completes only once nothing else can move
  - an input no workflow in the design sends arrives when first awaited
  - a call succeeds on its first attempt; one with no dispatch edge in the
    graph (its target unhosted or external) resolves with no attempt; a Nexus
    operation resolves like an activity, its backing workflow not walked
  - a timer fires once no run can move: in order of literal durations, or of
    arming where one is an expression; equal times go to the first armed. The
    clock advances only while every live timer is literal, so a literal timer
    armed after an expression timer fires is due against the clock as it then
    stands
  - a started run runs to its first wait before its starter goes on
  - a send by ID reaches the latest running run of its target; a workflow the
    design signals but never starts is running when first signalled
  - a chain continues as new once: its successor runs, and the successor's own
    continue_as_new ends the walk
  - a walk that passes 10,000 events is an error`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmdutil.CodeToErr(run(args[0], path, args[1:]))
		},
	})
	cmd.Flags().StringVar(&path, "path", "", "the named path to take (Name or pkg.Name)")
	return cmd
}

func run(name, path string, inputs []string) int {
	p, warnings, err := Derive(name, path, inputs)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for _, w := range warnings {
		fmt.Fprintln(os.Stderr, cmdutil.FormatDiagnostic(w))
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(string(data))
	return 0
}

// Derive builds the design from inputs and derives the execution of workflow
// name, along the named path when path is not empty. It returns the payload
// with Execution filled, and the warnings a path that leaves a run open
// raises, which the payload does not carry. An error in the design, or in a
// .twfp a path along it reads, is an error whose message lists them; the
// payload beside an error may be partly filled.
func Derive(name, path string, inputs []string) (pipeline.Payload, []pipeline.Diagnostic, error) {
	p, err := pipeline.Build(inputs)
	if err != nil {
		return p, nil, err
	}
	var along *paths.Path
	if path != "" {
		if along, err = p.Paths.Find(path); err != nil {
			return p, nil, err
		}
	}
	var files map[string]bool // an error in a .twfp fails only a run along a path from that file
	if along != nil {
		files = along.Files()
	}
	var failed []string
	for _, d := range p.Diagnostics {
		if d.Severity == "error" && (!strings.HasSuffix(d.Site.File, ".twfp") || files[d.Site.File]) {
			failed = append(failed, cmdutil.FormatDiagnostic(d))
		}
	}
	if len(failed) > 0 {
		return p, nil, errors.New(strings.Join(failed, "\n"))
	}
	root, err := find(p, name)
	if err == nil {
		p.Execution, err = designed.Of(p.AST, p.Graph, root, along)
	}
	if err != nil {
		return p, nil, err
	}
	var warnings []pipeline.Diagnostic
	if along != nil {
		for _, ev := range designed.Open(p.AST, p.Execution, along) {
			warnings = append(warnings, incomplete(along, ev))
		}
	}
	return p, warnings, nil
}

// incomplete is the warning that path leaves a run open, waiting at ev.
func incomplete(path *paths.Path, ev execution.Event) pipeline.Diagnostic {
	at := ev.Stmt
	if i := strings.LastIndex(at, "› "); i >= 0 {
		at = at[i+len("› "):]
	}
	return pipeline.FromResolveError(&resolver.ResolveError{
		Msg:      fmt.Sprintf("path %s leaves %s open, waiting at %s", path.Name, ev.Lane, at),
		Severity: "warning", Line: path.Line, Column: path.Column,
		Kind: resolver.ErrPathRunIncomplete, Name: path.Name,
	}, path.SourceFile())
}

// find is the workflow name names: by its label, else by its bare name when
// one workflow has it.
func find(p pipeline.Payload, name string) (*ast.WorkflowDef, error) {
	var bare []*ast.WorkflowDef
	for _, def := range p.AST.Definitions {
		wf, ok := def.(*ast.WorkflowDef)
		if !ok {
			continue
		}
		if ast.Label(p.Graph.Packages, ast.PackageIDOf(wf, p.AST), wf.Name) == name {
			return wf, nil
		}
		if wf.Name == name {
			bare = append(bare, wf)
		}
	}
	switch len(bare) {
	case 0:
		return nil, fmt.Errorf("no workflow %s in the design", name)
	case 1:
		return bare[0], nil
	}
	return nil, fmt.Errorf("workflow %s is in %d packages; name it pkg.%s", name, len(bare), name)
}
