package designed

import (
	"fmt"
	"slices"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/execution"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/paths"
)

// The walk's choices: what the path answers at a statement, else a default.
// Each decision asks answer: a branch (an if, a switch), a for's passes, an
// await one's winner, an outside input's arrival, an outside lane's occur.

// answer is the answer of kind k at s on passes: of those whose scope holds,
// the innermost, the later among equals; nil for none.
func (e *engine) answer(k paths.Kind, s ast.Statement, passes map[*ast.ForStmt]int) *paths.Answer {
	var best *paths.Answer
	for i := range e.answers {
		a := &e.answers[i]
		if a.Kind == k && a.Stmt == s && holds(a.Scope, passes) && (best == nil || len(a.Scope) >= len(best.Scope)) {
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
// once per visit.
func (e *engine) occur(t *thread, s ast.Statement, ev *event) {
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
