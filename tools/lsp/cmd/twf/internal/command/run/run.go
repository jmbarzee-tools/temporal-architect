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
	"github.com/jmbarzee/temporal-architect/tools/lsp/pipeline"
	"github.com/spf13/cobra"
)

// New builds the `run` command.
func New() *cobra.Command {
	return cmdutil.Silence(&cobra.Command{
		Use:   "run <Workflow> <file|dir...>",
		Short: "Derive a workflow's execution from the design, with no input",
		Long: `Derive the execution of one workflow, and of every run it reaches, from the
design alone, and print the payload (ast, parserGraph, diagnostics) with its
execution filled. <Workflow> is Name, or pkg.Name where names collide.

The spec decides what it states. Every choice the design leaves to input takes
a default:
  - an if is not taken; a switch takes its else
  - a loop runs one pass, then leaves along its condition or its first break;
    a for: with neither holds its run there
  - among await one cases ready together, the first listed wins
  - an input no workflow in the design sends arrives when first awaited
  - a call succeeds on its first attempt; one with no dispatch edge in the
    graph (its target unhosted or external) resolves with no attempt

With no time in the design, an order is fixed too: every run moves before a
timer fires, the earliest armed first; a started run runs to its first wait
before its starter goes on; a send reaches the latest running run of its
target, and a workflow the design signals but never starts is running when
first signalled; close continue_as_new ends the walk of its chain.`,
		Args: cobra.MinimumNArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			return cmdutil.CodeToErr(run(args[0], args[1:]))
		},
	})
}

func run(name string, paths []string) int {
	p, err := pipeline.Build(paths)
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
	if err == nil {
		p.Execution, err = designed.Of(p.AST, p.Graph, root)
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
