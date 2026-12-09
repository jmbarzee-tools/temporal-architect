// Package designed derives a design's execution: the path of one workflow and
// of every run it reaches, in the execution contract, unaided or as a named
// path (spec 16) answers.
//
// It walks each run's flow graph a move at a time. The spec decides what it
// states; each such rule has a case under tools/spec/conformance. Every choice
// the design leaves to input is a move, the path's answer, else a default,
// listed first, and an order the spec has no time for is fixed by one;
// `twf run --help` lists them, each with a case in testdata. Of takes each
// state's first move; Search takes every move, to find the executions a
// check faults.
//
// A lane ends with an event of its own: its close, or the return or last
// statement of a body that ends without one; the failed end of an unrouted
// failure; or a stmt-less end, terminated under TERMINATE and cancelled after
// a cancellation request.
package designed

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"time"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/execution"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/flow"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/graph"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/paths"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/stmtid"
)

// most is how many events a walk takes before it gives up on an end.
const most = 10000

// Of derives the execution of root, a workflow of file, whose deployment
// graph is g, as path answers its choices; a nil path is the unaided one.
func Of(file *ast.File, g *graph.Graph, root *ast.WorkflowDef, path *paths.Path) (*execution.Execution, error) {
	d := index(file, g)
	if path != nil {
		d.answers = path.Answers
	}
	e := d.start(nil)
	e.hand(e.begin(root, d.nodes[d.key(root)], nil).threads[0])
	for len(e.events) < most {
		ms := e.moves()
		if len(ms) == 0 {
			break
		}
		ms[0]()
	}
	if len(e.events) >= most {
		return nil, fmt.Errorf("the unaided path of %s does not end within %d events", e.key(root), most)
	}
	return e.assemble(), nil
}

// design is what a walk reads and never changes, indexed once.
type design struct {
	file      *ast.File
	ids       *stmtid.Index
	edges     map[edgeAt]*execution.Edge // the first dispatch edge at each site, by its caller's node
	nodes     map[string]string          // each workflow's node, by its definition key
	flows     map[*ast.WorkflowDef]*flow.Graph
	fors      map[ast.Statement][]*ast.ForStmt // the fors around each statement, outermost first
	sent      map[*ast.WorkflowDef]map[string]bool
	started   map[*ast.WorkflowDef]bool
	yieldFree map[ast.Statement]bool // handlers that send, start, call, await and close nothing
	answers   []paths.Answer
}

// engine is one state of a walk over a design.
type engine struct {
	*design
	bounds   *Bounds             // the search's; nil for the walk
	occurred map[occurrence]bool // the occurs drawn, by answer and visit
	runs     []*run
	events   []*event
	floor    []*thread     // the threads mid-step, the last moving next
	seq      int           // the order things begin in: threads, waits, timers
	now      time.Duration // how long the literal timers fired so far have waited
	cut      bool          // a bound refused a move on the way here
	mark     int           // the events before the last move
}

func (d *design) start(b *Bounds) *engine {
	return &engine{design: d, bounds: b, occurred: map[occurrence]bool{}}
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
	follows   *run   // the run it continued as new from, and the run it continued as
	next      *run
	started   map[ast.Statement]*run // the latest child each statement started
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
	run         *run
	from, after *event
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
func index(file *ast.File, g *graph.Graph) *design {
	e := &design{
		file: file, ids: stmtid.Build(file), yieldFree: map[ast.Statement]bool{},
		edges: map[edgeAt]*execution.Edge{}, nodes: map[string]string{},
		flows: map[*ast.WorkflowDef]*flow.Graph{}, fors: map[ast.Statement][]*ast.ForStmt{},
		sent: map[*ast.WorkflowDef]map[string]bool{}, started: map[*ast.WorkflowDef]bool{},
	}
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
				e.yieldFree[h] = yieldFree(h.Body)
			}
			for _, h := range d.Updates {
				bodies = append(bodies, h.Body)
				e.yieldFree[h] = yieldFree(h.Body)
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
	return e
}

// yieldFree reports whether stmts send, start, call, await and close nothing.
func yieldFree(stmts []ast.Statement) bool {
	free := true
	ast.WalkStatements(stmts, func(s ast.Statement) bool {
		switch s.(type) {
		case *ast.SignalSendStmt, *ast.WorkflowCall, *ast.ActivityCall, *ast.NexusCall,
			*ast.AwaitStmt, *ast.AwaitOneBlock, *ast.AwaitAllBlock, *ast.PromiseStmt, *ast.CloseStmt:
			free = false
		}
		return free
	})
	return free
}

var dispatches = []string{graph.EdgeActivityCall, graph.EdgeWorkflowCall, graph.EdgeNexusCall, graph.EdgeSignalSend}

func (e *design) nest(stmts []ast.Statement, fors []*ast.ForStmt) {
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
func (e *design) scan(stmts []ast.Statement) {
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

func (e *design) key(def *ast.WorkflowDef) string {
	return graph.DefKey(graph.KindWorkflow, ast.QualifiedName(ast.PackageIDOf(def, e.file), def.Name))
}

// edge is the dispatch edge s takes from r's node.
func (e *engine) edge(r *run, s ast.Statement) *execution.Edge {
	return e.edges[edgeAt{r.node, ast.SiteOf(r.def.SourceFile, s)}]
}

// begin adds a run of def on node, started by the reach by, or from the top.
func (e *engine) begin(def *ast.WorkflowDef, node string, by *event) *run {
	r := &run{def: def, key: e.key(def), node: node, flow: e.flows[def], startedBy: by,
		arrivals: map[string]int{}, inflight: map[string]int{}, pending: map[string][]*arrival{}, conds: map[*ast.ConditionDecl]bool{}, promises: map[*ast.PromiseStmt]*promise{}, started: map[ast.Statement]*run{}}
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

// moves lists every move the state allows, the walk's first: the thread
// holding the floor goes on, or takes one of its arms; else a thread steps,
// in run order and then in the order the threads began to wait; else an
// await one's inline call case settles, the first case the path lets win
// first; else a timer fires, the one due first when every live timer's
// duration is a literal, else the earliest armed; else any call case
// settles. The search adds an arrival of each input from outside the design.
func (e *engine) moves() []func() {
	if t := e.top(); t != nil {
		if t.arms != nil {
			return t.arms
		}
		return []func(){func() { e.drive(t) }}
	}
	var ms []func()
	for _, r := range e.runs {
		if r.closed {
			continue
		}
		live := slices.DeleteFunc(slices.Clone(r.threads), func(t *thread) bool { return t.done })
		slices.SortStableFunc(live, func(a, b *thread) int { return cmp.Compare(a.since, b.since) })
		for _, t := range live {
			if t.wait != nil && !slices.ContainsFunc(t.wait.targets, func(x *target) bool { ok, _ := e.ready(r, x); return ok }) {
				continue
			}
			step := func() {
				if t.wait != nil {
					e.resolve(t)
				}
				e.push(t)
				e.drive(t)
			}
			if e.bounds != nil && t.arrival != nil && t.wait == nil && e.yieldFree[t.arrival.handler] {
				return []func(){step} // it arrives at once
			}
			ms = append(ms, step)
		}
	}
	settled := map[*target]bool{}
	settle := func(first bool) {
		for _, r := range e.runs {
			for _, t := range r.threads {
				if r.closed || t.done || t.wait == nil || t.wait.race == nil {
					continue
				}
				for _, x := range t.wait.targets {
					if x.barred {
						continue
					}
					if x.call != nil && !x.done && !settled[x] {
						settled[x] = true
						ms = append(ms, func() { e.complete(t, x) })
					}
					if first {
						break
					}
				}
			}
		}
	}
	settle(true)
	var live []*target
	for _, r := range e.runs {
		for _, t := range r.threads {
			if r.closed || t.done || t.wait == nil {
				continue
			}
			for _, x := range t.wait.targets {
				if x.timer > 0 && !x.fired && !x.barred {
					live = append(live, x)
				}
			}
		}
	}
	literal := !slices.ContainsFunc(live, func(x *target) bool { return !x.literal })
	slices.SortStableFunc(live, func(a, b *target) int {
		if literal && a.due != b.due {
			return cmp.Compare(a.due, b.due)
		}
		return cmp.Compare(a.timer, b.timer)
	})
	for _, x := range live {
		ms = append(ms, func() {
			x.fired = true
			if literal {
				e.now = max(e.now, x.due)
			}
		})
	}
	settle(false)
	if e.bounds != nil {
		ms = append(ms, e.inputs()...)
	}
	return ms
}

// inputs delivers, to each live run, a signal or update no workflow in the
// design sends it, while none of that name is pending or running.
func (e *engine) inputs() []func() {
	var ms []func()
	for _, r := range e.runs {
		if r.closed || r.def == nil {
			continue
		}
		var keys []string
		for _, h := range r.def.Signals {
			if !e.sent[r.def][h.Name] {
				keys = append(keys, signalKey(h.Name))
			}
		}
		for _, h := range r.def.Updates {
			keys = append(keys, updateKey(h.Name))
		}
		for _, k := range keys {
			if len(r.pending[k]) == 0 && r.inflight[k] == 0 {
				ms = append(ms, func() { e.deliver(r, k, nil) })
			}
		}
	}
	return ms
}

// push gives t the floor; top is the thread holding it; drop takes t off it.
func (e *engine) push(t *thread) { e.floor = append(e.floor, t) }

func (e *engine) top() *thread {
	if len(e.floor) == 0 {
		return nil
	}
	return e.floor[len(e.floor)-1]
}

func (e *engine) drop(t *thread) {
	e.floor = slices.DeleteFunc(e.floor, func(f *thread) bool { return f == t })
}

// hand gives the floor to ts, the first moving first. The walk runs each to
// its first wait now, taking the first move; the search takes them as moves.
func (e *engine) hand(ts ...*thread) {
	base := len(e.floor)
	for _, t := range slices.Backward(ts) {
		e.push(t)
	}
	for e.bounds == nil && len(e.floor) > base && len(e.events) < most {
		e.moves()[0]()
	}
}

// emit appends an event of kind at s to t's run, and the occurs a path
// answers after it.
func (e *engine) emit(t *thread, kind execution.Kind, s ast.Statement) *event {
	ev := e.add(t.run, kind, s, t.visit(e, s))
	e.occur(t, s, ev)
	return ev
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
	cancelled
)

// close ends r at by. A child it holds under TERMINATE ends at a stmt-less
// end of its own; the run that holds r sees it complete or fail.
func (e *engine) close(r *run, by *event, how ending) {
	if r.closed {
		return
	}
	r.closed, r.endedBy = true, by
	for _, c := range e.runs {
		if c.parent != r || c.closed {
			continue
		}
		switch c.policy {
		case "TERMINATE":
			e.close(c, e.serverEnd(c, execution.Terminated), terminated)
		case "REQUEST_CANCEL":
			e.cancel(c, by)
		}
	}
	if how == continued {
		e.continueAsNew(r)
		return
	}
	p := r.parent.current()
	if p == nil || p.closed || r.policy == "ABANDON" || how == terminated {
		return
	}
	end := e.add(p, execution.End, r.at, r.visit)
	end.Attempt, end.from = 1, by
	end.Outcome = map[ending]execution.Outcome{failed: execution.Failed, cancelled: execution.Cancelled}[how]
	r.first().result = end
}

// cancel requests r's cancellation, from by: the statement its body waits at
// fails cancelled, as does every timer and call it has in flight, and every
// child it holds is asked to cancel. Nothing routes the failure, so r closes
// cancelled.
func (e *engine) cancel(r *run, by *event) {
	if main := r.threads[0]; !main.done && main.wait != nil {
		end := e.emit(main, execution.End, main.wait.stmt)
		end.Outcome, end.from = execution.Cancelled, by
		if main.wait.race == nil {
			main.wait.targets = nil // its own timer or call is the statement's end
		}
	}
	for _, t := range r.threads {
		if t.done || t.wait == nil {
			continue
		}
		for i, x := range t.wait.targets {
			at := t.wait.stmt
			if t.wait.race != nil {
				at = t.wait.race.Cases[i]
			}
			if x.timer > 0 && !x.fired || x.call != nil && !x.done {
				end := e.emit(t, execution.End, at)
				end.Outcome = execution.Cancelled
				if x.attempt {
					end.Attempt = 1
				}
			}
		}
	}
	for _, c := range e.runs {
		if c.parent == r && !c.closed && c.policy != "ABANDON" {
			e.cancel(c, by)
		}
	}
	e.close(r, e.serverEnd(r, execution.Cancelled), cancelled)
}

// serverEnd appends the stmt-less end that closes r with outcome o.
func (e *engine) serverEnd(r *run, o execution.Outcome) *event {
	end := &event{Event: execution.Event{Kind: execution.End, Outcome: o}, run: r}
	e.events = append(e.events, end)
	return end
}

// last is r's latest event.
func (e *engine) last(r *run) *event {
	for _, ev := range slices.Backward(e.events) {
		if ev.run == r {
			return ev
		}
	}
	return nil
}

// continueAsNew starts r's successor, which its starter holds in r's place
// and which drops what was pending. A chain continues once: its second
// continue_as_new ends the walk.
func (e *engine) continueAsNew(r *run) {
	if r.follows != nil {
		e.cut = true
		return
	}
	n := e.begin(r.def, r.node, nil)
	n.follows, r.next = r, n
	n.parent, n.at, n.visit, n.policy = r.parent, r.at, r.visit, r.policy
	e.hand(n.threads[0])
}

// first is the run r's chain began with; current, the latest run of its chain.
func (r *run) first() *run {
	for r.follows != nil {
		r = r.follows
	}
	return r
}

func (r *run) current() *run {
	for r != nil && r.next != nil {
		r = r.next
	}
	return r
}

// assemble names the lanes and events: lanes ranked among their key's in
// start order, events numbered in their lane.
func (e *engine) assemble() *execution.Execution {
	at := map[*event]int{}
	for i, ev := range e.events {
		at[ev] = i
	}
	start := func(r *run) int {
		switch {
		case r.startedBy != nil:
			return at[r.startedBy]
		case r.follows != nil:
			return at[r.follows.endedBy]
		}
		return -1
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
		if ev.after != nil {
			ev.After = []string{ev.after.ID}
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
		if r.follows != nil {
			l.Follows = r.follows.id
		}
		x.Lanes = append(x.Lanes, l)
	}
	return x
}
