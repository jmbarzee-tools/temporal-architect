package designed

import (
	"crypto/sha256"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/execution"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/graph"
)

// Bounds limit a search: the passes of each for, the runs of each workflow
// by its definition key (one for a key it lacks), and the states explored.
// A run continues as new at most once.
type Bounds struct {
	Loops     int
	Instances map[string]int
	MaxStates int
}

// Defaults are the bounds Spike #779 chose.
var Defaults = Bounds{Loops: 2, MaxStates: 1_000_000}

func (b *Bounds) instances(key string) int {
	if n, ok := b.Instances[key]; ok {
		return n
	}
	return 1
}

// Result is what a search found, over how many states; Capped when
// MaxStates stopped it before the bounds were exhausted.
type Result struct {
	States   int
	Capped   bool
	Findings []Finding
}

// Finding is an execution that ends at a fault: Fault is its last event.
type Finding struct {
	Check, Message, Fault string
	Execution             *execution.Execution
}

// check judges a state: the fault it holds, as a message, or "". It reads
// the state and the events from mark, the ones its last move drew.
type check func(e *engine) string

// checks holds each check by name; each registers itself in its own file.
var checks = map[string]check{}

// Search explores, breadth-first, every execution of roots within b: each
// root runs b.Instances times from the top, every condition is a choice, any
// armed timer may fire, calls succeed, and each input from outside the
// design may arrive whenever none of its name is pending. A local step runs
// alone, a handler that yields nowhere runs at once, and a for's passes count
// only while its thread is inside it. Each check named, or every check, is
// judged at every state; its findings are the shortest, one per fault.
func Search(file *ast.File, g *graph.Graph, roots []*ast.WorkflowDef, b Bounds, names ...string) (Result, error) {
	if len(names) == 0 {
		for name := range checks {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if checks[name] == nil {
			return Result{}, fmt.Errorf("no check %q", name)
		}
	}
	type step struct {
		parent *step
		move   int
	}
	d := index(file, g)
	var res Result
	seen := map[[16]byte]bool{}
	found := map[string]bool{}
	for queue := []*step{nil}; len(queue) > 0; {
		s := queue[0]
		queue = queue[1:]
		var chain []int
		for x := s; x != nil; x = x.parent {
			chain = append(chain, x.move)
		}
		e := d.replay(roots, &b, chain)
		k := e.identity()
		if seen[k] {
			continue
		}
		if res.States == b.MaxStates {
			res.Capped = true
			break
		}
		seen[k] = true
		res.States++
		for i := range e.moves() {
			queue = append(queue, &step{s, i})
		}
		for _, name := range names {
			msg := checks[name](e)
			if msg == "" || len(e.events) == 0 {
				continue
			}
			x := e.assemble()
			fault := x.Events[len(x.Events)-1]
			id := fmt.Sprint(name, fault.Key())
			if !found[id] {
				found[id] = true
				res.Findings = append(res.Findings, Finding{name, msg, fault.ID, x})
			}
		}
	}
	return res, nil
}

// replay starts roots under b and takes the moves of chain, last first.
func (d *design) replay(roots []*ast.WorkflowDef, b *Bounds, chain []int) *engine {
	e := d.start(b)
	var mains []*thread
	for _, root := range roots {
		for range b.instances(d.key(root)) {
			mains = append(mains, e.begin(root, d.nodes[d.key(root)], nil).threads[0])
		}
	}
	e.hand(mains...)
	for _, i := range slices.Backward(chain) {
		e.mark = len(e.events)
		e.moves()[i]()
	}
	return e
}

// identity is what decides the state's future, and nothing that only names
// it, as events, visits, arrival numbers and the order things began in.
func (e *engine) identity() [16]byte {
	var b strings.Builder
	runs := map[*run]int{nil: -1}
	for i, r := range e.runs {
		runs[r] = i
	}
	fmt.Fprintf(&b, "%t\n", e.cut)
	for _, r := range e.runs {
		fmt.Fprintf(&b, "%s %d %d %t %s", r.key, runs[r.parent], runs[r.follows], r.closed, r.policy)
		if r.result != nil {
			fmt.Fprintf(&b, " result %s", r.result.Outcome)
		}
		var parts []string
		for c, set := range r.conds {
			if set {
				parts = append(parts, fmt.Sprintf("cond %p", c))
			}
		}
		for p, x := range r.promises {
			parts = append(parts, fmt.Sprintf("promise %p %t %t", p, x.resolved, x.failed))
		}
		for name, as := range r.pending {
			if len(as) > 0 {
				parts = append(parts, fmt.Sprintf("pending %s %d", name, len(as)))
			}
		}
		for name, n := range r.inflight {
			if n != 0 {
				parts = append(parts, fmt.Sprintf("inflight %s %d", name, n))
			}
		}
		for s, c := range r.started {
			parts = append(parts, fmt.Sprintf("started %p %d", s, runs[c]))
		}
		for _, t := range r.threads {
			if !t.done {
				parts = append(parts, e.describe(t, runs))
			}
		}
		sort.Strings(parts)
		fmt.Fprintf(&b, " {%s}\n", strings.Join(parts, "; "))
	}
	for _, t := range e.floor {
		fmt.Fprintf(&b, "floor %d %s\n", runs[t.run], e.describe(t, runs))
	}
	sum := sha256.Sum256([]byte(b.String()))
	return [16]byte(sum[:16])
}

// describe is t's part of the identity: where it stands, the passes of the fors
// around it, and what it waits on.
func (e *engine) describe(t *thread, runs map[*run]int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "thread %p/%d %t %t %t", t.at.At, t.at.Port, t.arms != nil, t.held, t.closing)
	if t.arrival != nil {
		fmt.Fprintf(&b, " arrival %s %t", t.arrival.name, t.drawn)
	}
	if t.branch != nil {
		fmt.Fprintf(&b, " branch %p %d", t.branch.node.At, t.branch.left)
	}
	if s, ok := t.at.At.(ast.Statement); ok {
		fors := e.fors[s]
		if f, ok := s.(*ast.ForStmt); ok {
			fors = append(slices.Clip(fors), f)
		}
		for _, f := range fors {
			fmt.Fprintf(&b, " pass %d", t.passes[f])
		}
	}
	if w := t.wait; w != nil {
		fmt.Fprintf(&b, " wait %p", w.stmt)
		for _, x := range w.targets {
			fmt.Fprintf(&b, " [%t %t %p %t %t %s %d %p %p", x.barred, x.done, x.call, x.timer > 0, x.fired, x.signal, runs[x.child], x.promise, x.cond)
			if x.join != nil {
				fmt.Fprintf(&b, " join %d", x.join.left)
			}
			b.WriteString("]")
		}
	}
	return b.String()
}
