package designed

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/execution"
)

// agentSandboxStates is the states the search explores on the agent-sandbox
// design, measured; a refinement may move it by a tenth, a lost reduction more.
const agentSandboxStates = 7259

// TestSearch searches the agent-sandbox design at one Agent, one Sandbox and
// two passes per loop: it ends within its bounds and finds a LeaseRelease
// refused because its Sandbox granted the lease, left its loop and closed.
func TestSearch(t *testing.T) {
	checks["late-release"] = func(e *engine) string {
		closed := slices.ContainsFunc(e.runs, func(r *run) bool { return r.def != nil && r.def.Name == "Sandbox" && r.closed })
		for _, ev := range e.events[e.mark:] {
			if closed && ev.Kind == execution.End && ev.Outcome == execution.Failed && strings.Contains(ev.Stmt, "LeaseRelease") {
				return "LeaseRelease sent to a Sandbox that closed"
			}
		}
		return ""
	}
	defer delete(checks, "late-release")
	p := load(t, filepath.Join("../../../visualizer/src/tree/designs", "agent-sandbox"))
	var agent []*ast.WorkflowDef
	for _, wf := range roots(p.AST) {
		if wf.Name == "Agent" {
			agent = append(agent, wf)
		}
	}
	res, err := Search(p.AST, p.Graph, agent, Defaults, "late-release")
	if err != nil {
		t.Fatal(err)
	}

	if res.Capped {
		t.Error("the search hit its cap; want it to exhaust its bounds")
	}
	if lo, hi := agentSandboxStates*9/10, agentSandboxStates*11/10; res.States < lo || res.States > hi {
		t.Errorf("explored %d states, want %d within a tenth", res.States, agentSandboxStates)
	}
	if len(res.Findings) == 0 {
		t.Fatal("no late LeaseRelease found")
	}
	for _, f := range res.Findings {
		for _, err := range execution.Check(f.Execution) {
			t.Errorf("finding at %s: %v", f.Fault, err)
		}
	}
	if _, err := Search(p.AST, p.Graph, agent, Defaults, "no-such-check"); err == nil {
		t.Error("Search with an unknown check = nil error, want one")
	}
}
