package designed

import (
	"fmt"
	"slices"
	"strings"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/execution"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/paths"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/stmtid"
)

// The walk's choices: what the path answers at a statement, else a default.
// Each decision asks answer: a branch (an if, a switch), a for's passes, an
// await one's winner, an outside input's arrival, an outside lane's occur.

// answer is the answer of kind k at s on passes: of those whose scope holds,
// the path's own before any it composes, then the innermost scope, then the
// later line; nil for none.
func (e *engine) answer(k paths.Kind, s ast.Statement, passes map[*ast.ForStmt]int) *paths.Answer {
	var best *paths.Answer
	for i := range e.answers {
		a := &e.answers[i]
		if a.Kind != k || a.Stmt != s || !holds(a.Scope, passes) {
			continue
		}
		if best == nil || a.Depth < best.Depth || a.Depth == best.Depth && len(a.Scope) >= len(best.Scope) {
			best = a
		}
	}
	return best
}

func holds(scope []paths.Pass, passes map[*ast.ForStmt]int) bool {
	for _, p := range scope {
		if !slices.Contains(p.N, passes[p.For]) {
			return false
		}
	}
	return true
}

// passes is how many passes t's for f runs: one unless answered.
func (e *engine) passes(t *thread, f *ast.ForStmt) int {
	if a := e.answer(paths.Loop, f, t.passes); a != nil {
		return a.Passes
	}
	return 1
}

// arrive delivers each input the path brings to t's run as f's pass begins.
func (e *engine) arrive(t *thread, f *ast.ForStmt) {
	for i := range e.answers {
		a := &e.answers[i]
		if a.Kind == paths.Arrive && a.Stmt == f && holds(a.Scope, t.passes) {
			e.deliver(t.run, a.Input, nil)
		}
	}
}

// scheduled reports whether the path says when input arrives at r, so it
// arrives only then.
func (e *engine) scheduled(r *run, input string) bool {
	return slices.ContainsFunc(e.answers, func(a paths.Answer) bool {
		id, _ := e.ids.Of(a.Stmt)
		return a.Kind == paths.Arrive && a.Input == input && id.Def == r.key
	})
}

// occurrence is one occur answer drawn on one visit.
type occurrence struct {
	answer *paths.Answer
	visit  string
}

// occur draws, after ev at s, the outside events the path answers there,
// once per visit: after a call's start, its end when it has no dispatch
// edge, and any other statement's first event.
func (e *engine) occur(t *thread, s ast.Statement, ev *event) {
	if ev.Kind == execution.Reach && calls(s) {
		return
	}
	visit := fmt.Sprint(ev.Visit)
	for i := range e.answers {
		a := &e.answers[i]
		k := occurrence{a, visit}
		if a.Kind != paths.Occur || a.Stmt != s || e.occurred[k] || !holds(a.Scope, t.passes) {
			continue
		}
		e.occurred[k] = true
		lane := e.participant(a.Lane)
		n := 1
		for _, x := range e.events {
			if x.run == lane {
				n++
			}
		}
		e.events = append(e.events, &event{Event: execution.Event{Kind: execution.Occur, Label: a.Label, Visit: []int{n}}, run: lane, after: ev})
	}
}

// calls reports whether s makes a call: an activity, workflow or Nexus call,
// or a promise, await or await one case of one.
func calls(s ast.Statement) bool {
	var on ast.AsyncTarget
	switch s := s.(type) {
	case *ast.ActivityCall, *ast.WorkflowCall, *ast.NexusCall:
		return true
	case *ast.PromiseStmt:
		on = s.Target
	case *ast.AwaitStmt:
		on = s.Target
	case *ast.AwaitOneCase:
		on = s.Target
	}
	switch on.(type) {
	case *ast.ActivityTarget, *ast.WorkflowTarget, *ast.NexusTarget:
		return true
	}
	return false
}

// Open is the last event of each run x leaves open whose workflow path
// answers for: where the run waits when the walk ends.
func Open(file *ast.File, x *execution.Execution, path *paths.Path) []execution.Event {
	ids := stmtid.Build(file)
	answered := map[string]bool{}
	for _, a := range path.Answers {
		if id, ok := ids.Of(a.Stmt); ok {
			answered[id.Def] = true
		}
	}
	var out []execution.Event
	for _, l := range x.Lanes {
		key, _, _ := strings.Cut(l.ID, " @")
		if l.EndedBy != "" || !answered[key] {
			continue
		}
		for _, ev := range slices.Backward(x.Events) {
			if ev.Lane == l.ID {
				out = append(out, ev)
				break
			}
		}
	}
	return out
}

// participant is the lane of the participant outside the design named name.
func (e *engine) participant(name string) *run {
	key := "outside:" + name
	for _, r := range e.runs {
		if r.key == key {
			return r
		}
	}
	r := &run{key: key, closed: true}
	e.runs = append(e.runs, r)
	return r
}
