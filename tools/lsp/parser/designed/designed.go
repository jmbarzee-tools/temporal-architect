// Package designed derives a design's execution with no input: the unaided
// path of one workflow and of every run it reaches, in the execution contract.
//
// It walks each run's flow graph. The spec decides what it states: arrivals,
// the await one tie, losing cases, await all's first failure,
// parent_close_policy and continue-as-new. Where the design leaves a choice to
// input, a run takes a default:
//   - an if is not taken; a switch takes its else
//   - a loop runs one pass, then leaves along its done edge or its first
//     break; a for: with neither holds its run there
//   - among await one cases ready together, the first listed wins
//   - an input no workflow in the design sends arrives when first awaited
//   - a call succeeds on its first attempt; one the graph has no dispatch edge
//     for, its target unhosted or external, resolves with no attempt
//
// The spec has no time, so an order is fixed too: every run moves before a
// timer fires, the earliest armed first; a run started in the execution runs
// to its first wait before its starter goes on; a send reaches the latest run
// of its target, and a run the design signals but never starts is running
// when first signalled; close continue_as_new ends its chain's walk, its
// successor being the next pass.
//
// Where the spec is silent the walk takes no behavior: a send to no running
// run arrives nowhere (#836), a body ending without close leaves its run open
// (#848), a REQUEST_CANCEL child runs on (#849), a losing await all case draws
// nothing more (#850), a failed update is never pending (#851).
package designed

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/execution"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/flow"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/graph"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/stmtid"
)

// most is how many events a walk takes before it gives up on an end.
const most = 10000

// Of derives the unaided execution of root, a workflow of file, whose
// deployment graph is g.
func Of(file *ast.File, g *graph.Graph, root *ast.WorkflowDef) (*execution.Execution, error) {
	e := &engine{
		file: file, ids: stmtid.Build(file),
		edges: map[edgeAt]*execution.Edge{}, nodes: map[string]string{},
		flows: map[*ast.WorkflowDef]*flow.Graph{}, fors: map[ast.Statement][]*ast.ForStmt{},
		sent: map[*ast.WorkflowDef]map[string]bool{}, started: map[*ast.WorkflowDef]bool{},
	}
	e.index(g)
	r := e.begin(root, e.nodes[e.key(root)], nil)
	e.drive(r.threads[0])
	for len(e.events) < most && (e.move() || e.fire()) {
	}
	if len(e.events) >= most {
		return nil, fmt.Errorf("the unaided path of %s does not end within %d events", e.key(root), most)
	}
	return e.assemble(), nil
}

type engine struct {
	file    *ast.File
	ids     *stmtid.Index
	edges   map[edgeAt]*execution.Edge // the first dispatch edge at each site, by its caller's node
	nodes   map[string]string          // each workflow's node, by its definition key
	flows   map[*ast.WorkflowDef]*flow.Graph
	fors    map[ast.Statement][]*ast.ForStmt // the fors around each statement, outermost first
	sent    map[*ast.WorkflowDef]map[string]bool
	started map[*ast.WorkflowDef]bool
	runs    []*run
	events  []*event
	seq     int // the order things begin in: threads, waits, timers
}

type edgeAt struct {
	from string
	site ast.Site
}

// run is one workflow run, a lane.
type run struct {
	def       *ast.WorkflowDef
	key, node string
	flow      *flow.Graph
	startedBy *event
	endedBy   *event
	parent    *run
	at        ast.Statement // the statement that started it, and its visit
	visit     []int
	policy    string // its parent_close_policy; "" from the top
	result    *event // the end its starter saw
	threads   []*thread
	arrivals  map[string]int // how many of each name have arrived
	inflight  map[string]int // arrivals of each name whose handler runs
	pending   map[string][]*arrival
	conds     map[*ast.ConditionDecl]bool
	promises  map[*ast.PromiseStmt]*promise
	closed    bool
	id        string
}

type event struct {
	execution.Event
	run  *run
	from *event
}

// arrival is one signal or update delivered to a run, from its send or, with
// none, from outside the design.
type arrival struct {
	name    string
	handler ast.Statement
	from    *event
}

// index reads the graph's nodes and dispatch edges, each workflow's flow and
// the fors around its statements, and what the design starts and signals.
func (e *engine) index(g *graph.Graph) {
	orphan := map[string]bool{}
	for _, n := range g.Nodes { // a hosted node before an orphan one
		orphan[n.ID] = n.Orphan
		if id, ok := e.nodes[n.Definition]; !ok || orphan[id] && !n.Orphan {
			e.nodes[n.Definition] = n.ID
		}
	}
	for _, x := range g.Edges {
		k := edgeAt{x.From, x.Site}
		if _, ok := e.edges[k]; !ok && slices.Contains(dispatches, x.Kind) {
			e.edges[k] = &execution.Edge{From: x.From, To: x.To, Kind: x.Kind}
		}
	}
	for _, def := range e.file.Definitions {
		switch d := def.(type) {
		case *ast.WorkflowDef:
			e.flows[d] = flow.Of(d)
			bodies := [][]ast.Statement{d.Body}
			for _, h := range d.Signals {
				bodies = append(bodies, h.Body)
			}
			for _, h := range d.Updates {
				bodies = append(bodies, h.Body)
			}
			for _, b := range bodies {
				e.nest(b, nil)
				e.scan(b)
			}
		case *ast.NexusServiceDef:
			for _, op := range d.Operations {
				if op.Workflow.Resolved != nil {
					e.started[op.Workflow.Resolved] = true
				}
				e.scan(op.Body)
			}
		}
	}
}

var dispatches = []string{graph.EdgeActivityCall, graph.EdgeWorkflowCall, graph.EdgeNexusCall, graph.EdgeSignalSend}

func (e *engine) nest(stmts []ast.Statement, fors []*ast.ForStmt) {
	for _, s := range stmts {
		e.fors[s] = fors
		inner := fors
		if f, ok := s.(*ast.ForStmt); ok {
			inner = append(slices.Clip(fors), f)
		}
		for _, b := range ast.ChildBlocks(s) {
			e.nest(b, inner)
		}
	}
}

// scan records the workflows stmts start and the signals they send.
func (e *engine) scan(stmts []ast.Statement) {
	ast.WalkStatements(stmts, func(s ast.Statement) bool {
		switch s := s.(type) {
		case *ast.WorkflowCall:
			if s.Workflow.Resolved != nil {
				e.started[s.Workflow.Resolved] = true
			}
		case *ast.SignalSendStmt:
			if wf := s.Target(); wf != nil {
				if e.sent[wf] == nil {
					e.sent[wf] = map[string]bool{}
				}
				e.sent[wf][s.Signal] = true
			}
		}
		return true
	}, ast.WithAsyncTargets(func(t ast.AsyncTarget, _ ast.Statement) bool {
		if w, ok := t.(*ast.WorkflowTarget); ok && w.Workflow.Resolved != nil {
			e.started[w.Workflow.Resolved] = true
		}
		return true
	}))
}

func (e *engine) key(def *ast.WorkflowDef) string {
	return graph.DefKey(graph.KindWorkflow, ast.QualifiedName(ast.PackageIDOf(def, e.file), def.Name))
}

// edge is the dispatch edge s takes from r's node.
func (e *engine) edge(r *run, s ast.Statement) *execution.Edge {
	return e.edges[edgeAt{r.node, ast.SiteOf(r.def.SourceFile, s)}]
}

// begin adds a run of def on node, started by the reach by, or from the top.
func (e *engine) begin(def *ast.WorkflowDef, node string, by *event) *run {
	r := &run{def: def, key: e.key(def), node: node, flow: e.flows[def], startedBy: by,
		arrivals: map[string]int{}, inflight: map[string]int{}, pending: map[string][]*arrival{}, conds: map[*ast.ConditionDecl]bool{}, promises: map[*ast.PromiseStmt]*promise{}}
	e.runs = append(e.runs, r)
	main := r.flow.Bodies()[0]
	e.spawn(r, main.Entry, ast.BodyWorkflow, nil)
	return r
}

func (e *engine) spawn(r *run, at flow.Node, ctx ast.BodyContext, prefix []int) *thread {
	e.seq++
	t := &thread{run: r, at: at, ctx: ctx, prefix: prefix, passes: map[*ast.ForStmt]int{}, since: e.seq}
	r.threads = append(r.threads, t)
	return t
}

// move takes the first step any thread can, in run order and then in the
// order the threads began to wait; false when none can.
func (e *engine) move() bool {
	for _, r := range e.runs {
		if r.closed {
			continue
		}
		live := slices.DeleteFunc(slices.Clone(r.threads), func(t *thread) bool { return t.done })
		slices.SortStableFunc(live, func(a, b *thread) int { return cmp.Compare(a.since, b.since) })
		for _, t := range live {
			if t.wait == nil || e.resolve(t) {
				e.drive(t)
				return true
			}
		}
	}
	return false
}

// fire fires the earliest armed timer any live wait holds; false when none does.
func (e *engine) fire() bool {
	var first *target
	for _, r := range e.runs {
		for _, t := range r.threads {
			if r.closed || t.done || t.wait == nil {
				continue
			}
			for _, x := range t.wait.targets {
				if x != nil && x.timer > 0 && !x.fired && (first == nil || x.timer < first.timer) {
					first = x
				}
			}
		}
	}
	if first != nil {
		first.fired = true
	}
	return first != nil
}

// emit appends an event of kind at s to t's run.
func (e *engine) emit(t *thread, kind execution.Kind, s ast.Statement) *event {
	return e.add(t.run, kind, s, t.visit(e, s))
}

func (e *engine) add(r *run, kind execution.Kind, s ast.Statement, visit []int) *event {
	id, _ := e.ids.Of(s)
	ev := &event{Event: execution.Event{Kind: kind, Stmt: id.String(), Visit: visit}, run: r}
	e.events = append(e.events, ev)
	return ev
}

// ending is how a run ends.
type ending int

const (
	completed ending = iota
	failed
	continued
	terminated
)

// close ends r at by, and each child it holds under TERMINATE with it. The
// run that holds r sees it complete or fail.
func (e *engine) close(r *run, by *event, how ending) {
	if r.closed {
		return
	}
	r.closed, r.endedBy = true, by
	for _, c := range e.runs {
		if c.parent == r && !c.closed && c.policy == "TERMINATE" {
			e.close(c, by, terminated)
		}
	}
	p := r.parent
	if p == nil || p.closed || r.policy == "ABANDON" || how == continued || how == terminated {
		return
	}
	end := e.add(p, execution.End, r.at, r.visit)
	end.Attempt, end.from = 1, by
	if how == failed {
		end.Outcome = execution.Failed
	}
	r.result = end
}

// assemble names the lanes and events: lanes ranked among their key's in
// start order, events numbered in their lane.
func (e *engine) assemble() *execution.Execution {
	at := map[*event]int{}
	for i, ev := range e.events {
		at[ev] = i
	}
	start := func(r *run) int {
		if r.startedBy == nil {
			return -1
		}
		return at[r.startedBy]
	}
	byKey := map[string][]*run{}
	for _, r := range e.runs {
		byKey[r.key] = append(byKey[r.key], r)
	}
	for _, same := range byKey {
		slices.SortStableFunc(same, func(a, b *run) int { return start(a) - start(b) })
		for i, r := range same {
			r.id = r.key
			if len(same) > 1 {
				r.id += " @" + strconv.Itoa(i+1)
			}
		}
	}
	x := &execution.Execution{Lanes: []execution.Lane{}, Events: []execution.Event{}}
	count := map[*run]int{}
	for _, ev := range e.events {
		count[ev.run]++
		ev.ID, ev.Lane = ev.run.id+"/"+strconv.Itoa(count[ev.run]), ev.run.id
	}
	for _, ev := range e.events {
		if ev.from != nil {
			ev.From = ev.from.ID
		}
		x.Events = append(x.Events, ev.Event)
	}
	for _, r := range e.runs {
		l := execution.Lane{ID: r.id, Node: r.node}
		if r.startedBy != nil {
			l.StartedBy = r.startedBy.ID
		}
		if r.endedBy != nil {
			l.EndedBy = r.endedBy.ID
		}
		x.Lanes = append(x.Lanes, l)
	}
	return x
}
