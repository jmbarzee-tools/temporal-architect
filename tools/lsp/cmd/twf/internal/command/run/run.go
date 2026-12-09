// Package run implements `twf run` — derive a workflow's execution from the
// design.
package run

import (
	"encoding/json"
	"fmt"
	"os"

	"github.com/jmbarzee/temporal-architect/tools/lsp/cmd/twf/internal/cmdutil"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/designed"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/paths"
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
	p, err := pipeline.Build(inputs)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	for _, d := range p.Diagnostics {
		if d.Severity == "error" {
			fmt.Fprintln(os.Stderr, cmdutil.FormatDiagnostic(d))
		}
	}
	if pipeline.Summarize(p.AST, p.Diagnostics).Errors > 0 {
		return 1
	}
	root, err := find(p, name)
	var along *paths.Path
	if err == nil && path != "" {
		along, err = p.Paths.Find(path)
	}
	if err == nil {
		p.Execution, err = designed.Of(p.AST, p.Graph, root, along)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	fmt.Println(string(data))
	return 0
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
