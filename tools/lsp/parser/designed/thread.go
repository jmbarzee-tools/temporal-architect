package designed

import (
	"slices"
	"strings"
	"time"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/effective"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/execution"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/flow"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/paths"
)

// thread is where one body of a run stands: the workflow's own, a handler's
// for one arrival, an await all's branch, or a promise waiting to resolve.
type thread struct {
	run    *run
	at     flow.Node
	ctx    ast.BodyContext
	prefix []int // the arrival a handler runs for
	passes map[*ast.ForStmt]int
	since  int // when it began, or began its wait
	wait   *wait
	done   bool
	// arrival is a handler's, drawn once it runs; branch, the await all a
	// branch ends at; promise, what a promise's thread resolves.
	arrival *arrival
	drawn   bool
	branch  *join
	promise *promise
	// arms are the moves t decides among; held, that the search let another
	// run move before t starts a run or closes; closing, that t's close ran
	// the handlers of the arrivals before it.
	arms    []func()
	held    bool
	closing bool
}

// wait is what a blocked thread waits on: one target, or an await one's
// targets in case order.
type wait struct {
	stmt    ast.Statement
	targets []*target
	race    *ast.AwaitOneBlock
}

// target is one thing a wait can resolve on.
type target struct {
	barred  bool          // a case the path does not let win: it never resolves
	done    bool          // resolved: a call once it completes
	call    ast.Statement // an inline call case, and whether it started an attempt
	attempt bool
	timer   int           // its arm order; 0 for no timer
	due     time.Duration // when it fires, for a literal duration
	literal bool
	fired   bool
	signal  string
	child   *run
	promise *promise
	cond    *ast.ConditionDecl
	join    *join
}

type promise struct{ resolved, failed bool }

// join is an await all's branches still running.
type join struct {
	node    flow.Node
	left    int
	threads []*thread
}

func (t *thread) visit(e *engine, s ast.Statement) []int {
	v := slices.Clone(t.prefix)
	for _, f := range e.fors[s] {
		v = append(v, max(t.passes[f], 1))
	}
	if f, ok := s.(*ast.ForStmt); ok {
		v = append(v, t.passes[f])
	}
	return v
}

// drive steps t, holding the floor, until it waits, ends, decides or hands
// the floor on; it leaves the floor once it waits or ends.
func (e *engine) drive(t *thread) {
	if t.arrival != nil && !t.drawn {
		t.drawn = true
		ev := e.add(t.run, execution.Arrive, t.arrival.handler, t.prefix)
		ev.from = t.arrival.from
	}
	for !t.done && t.wait == nil && !t.run.closed && t.arms == nil && e.top() == t && len(e.events) < most {
		e.exec(t)
	}
	if t.done || t.wait != nil || t.run.closed {
		e.drop(t)
	}
}

// decide holds t at s until a move takes one of arms, the walk's first; with
// none, a bound refused every arm and t holds for good.
func (e *engine) decide(t *thread, s ast.Statement, arms ...func()) {
	if len(arms) == 0 {
		e.cut = true
		e.block(t, s)
		return
	}
	for _, a := range arms {
		t.arms = append(t.arms, func() {
			t.arms = nil
			a()
			e.drive(t)
		})
	}
}

// hold reports whether the search holds t before s, which starts a run or
// closes one, so another run may move first; past the instance bound, t
// holds for good.
func (e *engine) hold(t *thread, s ast.Statement) bool {
	if e.bounds == nil || t.closing || !closes(s) && len(starts(s)) == 0 {
		return false
	}
	if t.held = !t.held; t.held {
		e.drop(t)
		return true
	}
	for _, def := range starts(s) {
		if e.count(def) >= e.bounds.instances(e.key(def)) {
			e.cut = true
			e.block(t, s)
			return true
		}
	}
	return false
}

func closes(s ast.Statement) bool {
	_, ok := s.(*ast.CloseStmt)
	return ok
}

// starts is the workflows s starts.
func starts(s ast.Statement) []*ast.WorkflowDef {
	var out []*ast.WorkflowDef
	add := func(on ast.AsyncTarget) {
		if w, ok := on.(*ast.WorkflowTarget); ok && w.Workflow.Resolved != nil {
			out = append(out, w.Workflow.Resolved)
		}
	}
	switch s := s.(type) {
	case *ast.WorkflowCall:
		if s.Workflow.Resolved != nil {
			out = append(out, s.Workflow.Resolved)
		}
	case *ast.AwaitStmt:
		add(s.Target)
	case *ast.PromiseStmt:
		add(s.Target)
	case *ast.AwaitOneBlock:
		for _, c := range s.Cases {
			add(c.Target)
		}
	}
	return out
}

// count is how many chains of def have begun.
func (e *engine) count(def *ast.WorkflowDef) int {
	n := 0
	for _, r := range e.runs {
		if r.def == def && r.follows == nil {
			n++
		}
	}
	return n
}

// goTo moves t along x, counting a for's pass on reaching it.
func (t *thread) goTo(x flow.Edge) {
	t.at = x.To
	if f, ok := x.To.At.(*ast.ForStmt); ok && x.To.Port == flow.Stmt {
		passes := map[*ast.ForStmt]int{}
		for k, v := range t.passes {
			passes[k] = v
		}
		passes[f] = 1
		if t.run.flow.Back(x) {
			passes[f] = t.passes[f] + 1
		}
		t.passes = passes
	}
}

func (t *thread) follow(k flow.Kind) {
	for _, x := range t.run.flow.Out(t.at) {
		if x.Kind == k {
			t.goTo(x)
			return
		}
	}
	t.done = true
}

func (e *engine) block(t *thread, s ast.Statement, targets ...*target) {
	e.seq++
	t.since, t.wait = e.seq, &wait{stmt: s, targets: targets}
}

// exec runs the point t stands at.
func (e *engine) exec(t *thread) {
	n, r := t.at, t.run
	switch n.Port {
	case flow.Entry:
		t.follow(flow.Next)
		return
	case flow.Exit:
		switch a := t.arrival; {
		case a != nil: // the handler returned
			r.inflight[a.name]--
			r.pending[a.name] = append(r.pending[a.name], a)
		case n == r.flow.Bodies()[0].Exit: // the body ended without close, so completes
			if last := e.last(r); last != nil {
				e.close(r, last, completed)
			}
		}
		t.done = true
		return
	case flow.Join:
		if t.branch != nil && t.branch.node == n {
			t.branch.left--
			t.done = true
			return
		}
		t.follow(flow.Next)
		return
	}
	s := n.At.(ast.Statement)
	if e.hold(t, s) {
		return
	}
	switch s := s.(type) {
	case *ast.IfStmt:
		e.emit(t, execution.Reach, s)
		then, els := func() { t.follow(flow.Then) }, func() { t.follow(flow.Else) }
		if a := e.answer(paths.Take, s, t.passes); a != nil && !a.Else {
			e.decide(t, s, then, els)
			return
		}
		e.decide(t, s, els, then)
	case *ast.SwitchBlock:
		e.emit(t, execution.Reach, s)
		arms := []func(){func() { t.follow(flow.Default) }}
		a := e.answer(paths.Take, s, t.passes)
		for _, x := range r.flow.Out(n) {
			switch {
			case x.Kind != flow.Case:
			case a != nil && x.To.At == a.Case:
				arms = slices.Insert(arms, 0, func() { t.goTo(x) })
			default:
				arms = append(arms, func() { t.goTo(x) })
			}
		}
		e.decide(t, s, arms...)
	case *ast.ForStmt:
		p := t.passes[s]
		enter := func() {
			e.emit(t, execution.Reach, s)
			e.arrive(t, s)
			t.follow(flow.Iterate)
		}
		leave := func() {
			if p == 1 { // no pass: reached, never entered
				e.emit(t, execution.Reach, s)
			}
			e.leave(t, s)
		}
		arms := []func(){enter, leave}
		if p > e.passes(t, s) {
			arms = []func(){leave, enter}
		}
		if e.bounds != nil { // a pass past the bound, or a leave the for has no edge for, is refused
			arms = arms[:0]
			if p <= e.bounds.Loops {
				arms = append(arms, enter)
			}
			if slices.ContainsFunc(r.flow.Out(n), func(x flow.Edge) bool { return x.Kind == flow.Done }) {
				arms = append(arms, leave)
			}
		}
		e.decide(t, s, arms...)
	case *ast.ActivityCall:
		e.call(t, s, false)
		t.follow(flow.Next)
	case *ast.NexusCall:
		e.call(t, s, s.Detach)
		t.follow(flow.Next)
	case *ast.WorkflowCall:
		reach := e.dispatch(t, s)
		child := e.child(t, s, reach, s.Workflow.Resolved, s.Mode == ast.CallDetach)
		if child == nil || s.Mode == ast.CallDetach {
			t.follow(flow.Next)
			return
		}
		e.block(t, s, &target{child: child})
	case *ast.SignalSendStmt:
		if !e.send(t, s, e.dispatch(t, s)) { // refused: no run is running
			end := e.emit(t, execution.End, s)
			end.Outcome = execution.Failed
			e.fail(t, end)
			return
		}
		e.block(t, s, &target{done: true}) // a send yields while Temporal accepts it
	case *ast.AwaitStmt:
		if x := e.arm(t, s, s.Target, true); x != nil {
			e.block(t, s, x)
			e.outside(r, x)
			return
		}
		t.follow(flow.Next)
	case *ast.PromiseStmt:
		p := &promise{resolved: true}
		if x := e.arm(t, s, s.Target, true); x != nil {
			w := e.spawn(r, n, t.ctx, t.prefix)
			w.passes, w.promise, p.resolved = t.passes, p, false
			e.block(w, s, x)
			e.outside(r, x)
		}
		r.promises[s] = p
		t.follow(flow.Next)
	case *ast.AwaitAllBlock:
		e.emit(t, execution.Reach, s)
		e.block(t, s, &target{join: e.branches(t, n)})
	case *ast.AwaitOneBlock:
		e.emit(t, execution.Reach, s)
		var targets []*target
		for _, c := range s.Cases {
			var x *target
			if c.AwaitAll != nil {
				x = &target{join: e.branches(t, flow.Node{At: c})}
			} else if x = e.arm(t, c, c.Target, false); x == nil {
				x = &target{done: true}
			}
			targets = append(targets, x)
		}
		if a := e.answer(paths.Take, s, t.passes); a != nil {
			for i, c := range s.Cases {
				targets[i].barred = c != a.Case
			}
		}
		e.block(t, s, targets...)
		t.wait.race = s
		for _, x := range targets { // only the case that wins takes outside input
			if !x.barred && e.outside(r, x) {
				break
			}
		}
	case *ast.CloseStmt:
		if !t.closing { // an arrival before the close runs its handler first
			t.closing = true
			hs := slices.DeleteFunc(slices.Clone(r.threads), func(h *thread) bool { return h.arrival == nil || h.drawn })
			if len(hs) > 0 {
				e.hand(hs...)
				return
			}
		}
		reach := e.emit(t, execution.Reach, s)
		e.close(r, reach, [...]ending{ast.CloseComplete: completed, ast.CloseFailWorkflow: failed, ast.CloseContinueAsNew: continued}[s.Reason])
	case *ast.SetStmt:
		e.emit(t, execution.Reach, s)
		r.conds[s.Condition.Resolved] = true
		t.follow(flow.Next)
	case *ast.UnsetStmt:
		e.emit(t, execution.Reach, s)
		r.conds[s.Condition.Resolved] = false
		t.follow(flow.Next)
	default:
		e.emit(t, execution.Reach, s)
		t.follow(flow.Next)
	}
}

// leave ends a for's one pass: along its done edge, else where its first break
// goes; a for with neither holds t.
func (e *engine) leave(t *thread, f *ast.ForStmt) {
	for _, x := range t.run.flow.Out(t.at) {
		if x.Kind == flow.Done {
			t.goTo(x)
			return
		}
	}
	if b := firstBreak(f.Body); b != nil {
		t.goTo(t.run.flow.Out(flow.Node{At: b})[0])
		return
	}
	e.block(t, f)
}

// firstBreak is the first break in stmts that leaves the for holding them.
func firstBreak(stmts []ast.Statement) *ast.BreakStmt {
	for _, s := range stmts {
		switch s := s.(type) {
		case *ast.BreakStmt:
			return s
		case *ast.ForStmt:
			continue
		}
		for _, b := range ast.ChildBlocks(s) {
			if found := firstBreak(b); found != nil {
				return found
			}
		}
	}
	return nil
}

// dispatch reaches s, along its edge when it has one.
func (e *engine) dispatch(t *thread, s ast.Statement) *event {
	reach := e.emit(t, execution.Reach, s)
	reach.Edge = e.edge(t.run, s)
	return reach
}

// call makes an activity or nexus call: its first attempt succeeds, or with no
// edge it resolves with none. A detached call is done once started.
func (e *engine) call(t *thread, s ast.Statement, detach bool) {
	reach := e.dispatch(t, s)
	if reach.Edge != nil {
		e.emit(t, execution.Start, s).Attempt = 1
		if !detach {
			e.emit(t, execution.End, s).Attempt = 1
		}
	} else if !detach {
		e.emit(t, execution.End, s)
	}
}

// child starts the run of def that reach dispatches, and hands it the floor
// to its first wait; nil when reach has no edge, an attached call then resolving with no attempt.
func (e *engine) child(t *thread, s ast.Statement, reach *event, def *ast.WorkflowDef, detach bool) *run {
	if reach.Edge == nil || def == nil {
		if !detach {
			e.emit(t, execution.End, s)
		}
		return nil
	}
	e.emit(t, execution.Start, s).Attempt = 1
	c := e.begin(def, reach.Edge.To, reach)
	c.parent, c.at, c.visit, c.policy = t.run, s, t.visit(e, s), "TERMINATE"
	t.run.started[s] = c
	if opts, ok := effective.Of(s); ok && opts["parent_close_policy"].OptionEntry != nil {
		c.policy = opts["parent_close_policy"].Value
	}
	e.hand(c.threads[0])
	return c
}

// send delivers s's signal: through a handle to the child it holds, to the
// sender's parent, or by ID to the latest running run of its target, where a
// target the design never starts is running from the top when first signalled,
// its handler running before its first statement. False when no run is running.
func (e *engine) send(t *thread, s *ast.SignalSendStmt, reach *event) bool {
	def := s.Target()
	var to *run
	switch {
	case s.Head.Kind == ast.SendHeadHandle:
		to = t.run.started[s.Head.Handle.Resolved].current()
	case s.Head.Address != nil && s.Head.Address.ID.Kind == ast.IDParent:
		to = t.run.parent.current()
	default:
		for _, c := range slices.Backward(e.runs) {
			if !c.closed && (reach.Edge != nil && c.node == reach.Edge.To || reach.Edge == nil && c.def == def) {
				to = c
				break
			}
		}
	}
	if to == nil && def != nil && !e.started[def] && s.Head.Kind == ast.SendHeadType {
		node := e.nodes[e.key(def)]
		if reach.Edge != nil {
			node = reach.Edge.To
		}
		if e.bounds != nil && e.count(def) >= e.bounds.instances(e.key(def)) {
			e.cut = true // past the instance bound, the signal is taken and goes nowhere
			return true
		}
		to = e.begin(def, node, nil)
		if h := e.deliver(to, signalKey(s.Signal), reach); h != nil {
			e.hand(h, to.threads[0])
		} else {
			e.hand(to.threads[0])
		}
		return true
	}
	if to == nil || to.closed {
		return false
	}
	e.deliver(to, signalKey(s.Signal), reach)
	return true
}

func signalKey(name string) string { return "signal " + name }
func updateKey(name string) string { return "update " + name }

// deliver starts the handler of the arrival key on r, from the send that
// caused it, and returns its thread.
func (e *engine) deliver(r *run, key string, from *event) *thread {
	var decl ast.Node
	for _, h := range r.def.Signals {
		if signalKey(h.Name) == key {
			decl = h
		}
	}
	for _, h := range r.def.Updates {
		if updateKey(h.Name) == key {
			decl = h
		}
	}
	i := slices.IndexFunc(r.flow.Bodies(), func(b *flow.Body) bool { return b.Owner == decl })
	if i < 0 {
		return nil
	}
	b := r.flow.Bodies()[i]
	r.arrivals[key]++
	r.inflight[key]++
	h := e.spawn(r, b.Entry, b.Context, []int{r.arrivals[key]})
	h.arrival = &arrival{key, b.Owner.(ast.Statement), from}
	return h
}

// outside reports whether x waits on input no workflow in the design sends,
// and delivers it when none is pending or on its way.
func (e *engine) outside(r *run, x *target) bool {
	name, signal := strings.CutPrefix(x.signal, "signal ")
	if x.signal == "" || signal && e.sent[r.def][name] {
		return false
	}
	if e.bounds == nil && !e.scheduled(r, x.signal) && len(r.pending[x.signal]) == 0 && r.inflight[x.signal] == 0 {
		e.deliver(r, x.signal, nil)
	}
	return true
}

// arm starts what s waits on through target: a timer, a call, a run, or a
// wait on an arrival, a promise or a condition, as on says. It reaches s when s opens
// something, or always; nil when the target resolved at once.
func (e *engine) arm(t *thread, s ast.Statement, on ast.AsyncTarget, always bool) *target {
	r := t.run
	switch tg := on.(type) {
	case *ast.TimerTarget:
		e.emit(t, execution.Reach, s)
		e.seq++
		x := &target{timer: e.seq}
		if d, ok := duration(tg.Duration); ok {
			x.due, x.literal = e.now+d, true
		}
		return x
	case *ast.ActivityTarget, *ast.NexusTarget:
		if always {
			e.call(t, s, false)
			return nil
		}
		reach := e.dispatch(t, s) // an inline case completes once nothing else can move
		if reach.Edge != nil {
			e.emit(t, execution.Start, s).Attempt = 1
		}
		return &target{call: s, attempt: reach.Edge != nil}
	case *ast.WorkflowTarget:
		if c := e.child(t, s, e.dispatch(t, s), tg.Workflow.Resolved, false); c != nil {
			return &target{child: c}
		}
		return nil
	}
	if always {
		e.emit(t, execution.Reach, s)
	}
	switch tg := on.(type) {
	case *ast.SignalTarget:
		return &target{signal: signalKey(tg.Signal.Name)}
	case *ast.UpdateTarget:
		return &target{signal: updateKey(tg.Update.Name)}
	case *ast.IdentTarget:
		if p := tg.Resolved.Promise; p != nil && r.promises[p] != nil {
			return &target{promise: r.promises[p]}
		}
		if c := tg.Resolved.Condition; c != nil {
			return &target{cond: c}
		}
	}
	return nil
}

// branches starts a thread for each branch of the await all at n.
func (e *engine) branches(t *thread, n flow.Node) *join {
	j := &join{node: flow.Node{At: n.At, Port: flow.Join}}
	for _, x := range t.run.flow.Out(n) {
		if x.Kind == flow.Branch {
			b := e.spawn(t.run, n, t.ctx, t.prefix)
			b.passes, b.branch = t.passes, j
			b.goTo(x)
			j.left++
			j.threads = append(j.threads, b)
		}
	}
	return j
}

// ready reports whether x has resolved, and whether it failed.
func (e *engine) ready(r *run, x *target) (ok, bad bool) {
	switch {
	case x.barred:
		return false, false
	case x.done:
		return true, false
	case x.timer > 0:
		return x.fired, false
	case x.signal != "":
		return len(r.pending[x.signal]) > 0, false
	case x.child != nil:
		return x.child.result != nil, x.child.result != nil && x.child.result.Outcome == execution.Failed
	case x.promise != nil:
		return x.promise.resolved, x.promise.failed
	case x.cond != nil:
		return r.conds[x.cond], false
	case x.join != nil:
		return x.join.left == 0, false
	}
	return false, false
}

// resolve ends t's wait if one of its targets is ready: an await one's first
// listed ready case wins. It draws the end of what resolved; a run's end was
// drawn at its close.
func (e *engine) resolve(t *thread) bool {
	w, r := t.wait, t.run
	win := slices.IndexFunc(w.targets, func(x *target) bool { ok, _ := e.ready(r, x); return ok })
	if win < 0 {
		return false
	}
	x := w.targets[win]
	_, bad := e.ready(r, x)
	at := w.stmt
	if w.race != nil {
		at = w.race.Cases[win]
	}
	t.wait = nil
	var end *event
	switch {
	case x.child != nil:
		end = x.child.result
	case x.done:
	case x.join != nil && w.race == nil:
	default:
		end = e.emit(t, execution.End, at)
		if x.signal != "" {
			a := r.pending[x.signal][0]
			r.pending[x.signal] = r.pending[x.signal][1:]
			end.from = a.from
		}
	}
	for i, y := range w.targets {
		switch {
		case i == win:
		case y.timer > 0 && !y.fired:
			e.emit(t, execution.End, w.race.Cases[i]).Outcome = execution.Cancelled
		case y.call != nil && !y.done: // a losing call runs on, and succeeds
			e.complete(t, y)
		case y.join != nil: // its branches go as inline cases of their kind
			for _, b := range y.join.threads {
				if !b.done && b.wait != nil && slices.ContainsFunc(b.wait.targets, func(z *target) bool { return z.timer > 0 && !z.fired }) {
					e.emit(b, execution.End, b.wait.stmt).Outcome = execution.Cancelled
				}
				b.done = true
			}
		}
	}
	switch {
	case bad:
		e.fail(t, end)
	case t.promise != nil:
		t.promise.resolved, t.done = true, true
	case x.join != nil:
		t.at = x.join.node
	case w.race != nil:
		t.at = flow.Node{At: at}
		t.follow(flow.Next)
	default:
		t.follow(flow.Next)
	}
	return true
}

// fail routes a failure nothing routes: it fails the run from the main body
// or a signal handler, and only the update from an update handler.
func (e *engine) fail(t *thread, by *event) {
	r := t.run
	if t.promise != nil {
		t.promise.resolved, t.promise.failed, t.done = true, true, true
		return
	}
	if t.ctx != ast.BodyUpdateHandler {
		e.close(r, by, failed)
		return
	}
	for _, u := range r.threads {
		if u.ctx == ast.BodyUpdateHandler && slices.Equal(u.prefix, t.prefix) {
			u.done = true // the update failed, so its arrival is not pending
			if u.arrival != nil {
				r.inflight[u.arrival.name]--
			}
		}
	}
}

// complete ends the inline call case x of t's await one: its first attempt
// succeeds, or with none it resolves.
func (e *engine) complete(t *thread, x *target) {
	end := e.emit(t, execution.End, x.call)
	if x.attempt {
		end.Attempt = 1
	}
	x.done = true
}

// duration reads a literal DURATION, as 30s, 5m, 2h or 1d.
func duration(s string) (time.Duration, bool) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		d, err := time.ParseDuration(n + "h")
		return 24 * d, err == nil
	}
	d, err := time.ParseDuration(s)
	return d, err == nil
}
