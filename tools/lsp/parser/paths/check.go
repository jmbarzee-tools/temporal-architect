package paths

import (
	"fmt"
	"slices"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/graph"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/module"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/resolver"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/stmtid"
)

// Kind is what an answer answers.
type Kind int

const (
	Take   Kind = iota // an if, switch or await one: which branch
	Loop               // a for: how many passes
	Arrive             // an outside input arriving as a for's pass begins
	Occur              // an outside lane's event, after a statement's first
)

// Answer is one choice a path makes at Stmt, on the passes Scope names.
type Answer struct {
	Kind  Kind
	Stmt  ast.Statement
	Scope []Pass
	// Depth is how many composes away the answer was written: 0 for the
	// path's own, which override every composed one.
	Depth int
	// Take: an if is taken unless Else; a switch takes Case, or its else; an
	// await one is won by Case.
	Else bool
	Case ast.Statement
	// Loop: the for's passes.
	Passes int
	// Arrive: "signal Name" or "update Name".
	Input string
	// Occur: the outside lane and what occurred.
	Lane, Label string
}

// Pass scopes an answer to some passes of a for around it.
type Pass struct {
	For *ast.ForStmt
	N   []int
}

// Set is a run's paths.
type Set struct {
	paths  []*Path
	labels map[*Path]string
	used   map[string]map[string]bool // the qualifiers paths use, by package
}

// Uses reports whether a path of package pkg names something through
// qualifier, so its import is used.
func (s *Set) Uses(pkg, qualifier string) bool { return s.used[pkg][qualifier] }

// Find returns the path name names: by its label, `pkg.Path`, else by its
// bare name when one path has it.
func (s *Set) Find(name string) (*Path, error) {
	var bare []*Path
	for _, p := range s.paths {
		if s.labels[p] == name {
			return p, nil
		}
		if p.Name == name {
			bare = append(bare, p)
		}
	}
	switch len(bare) {
	case 0:
		return nil, fmt.Errorf("no path %s among the inputs", name)
	case 1:
		return bare[0], nil
	}
	return nil, fmt.Errorf("path %s is in %d packages; name it pkg.%s", name, len(bare), name)
}

// Check resolves files against design, whose packages include the files'
// own: each lane to its workflow, each head to its statement, each compose
// to its path. A lane through an import whose package is not in the run is
// external: what is under it answers nothing.
func Check(design *ast.File, files []*File) (*Set, []*resolver.ResolveError) {
	c := &checker{
		design: design, ids: stmtid.Build(design),
		pkgOf: map[string]string{}, defs: map[string]*ast.WorkflowDef{},
		byKey: map[string]*Path{}, done: map[*Path]bool{},
		set: &Set{labels: map[*Path]string{}, used: map[string]map[string]bool{}},
	}
	for _, p := range design.Packages {
		if p.Path != "" {
			c.pkgOf[p.Path] = p.ID
		}
	}
	for _, d := range design.Definitions {
		if wf, ok := d.(*ast.WorkflowDef); ok {
			c.defs[ast.QualifiedName(ast.PackageIDOf(wf, design), wf.Name)] = wf
		}
	}
	refs := ast.PackageRefs(design)
	var all []*Path
	reported := map[*Path]bool{}
	for _, f := range files {
		for _, p := range f.paths {
			all = append(all, p)
			key := ast.QualifiedName(f.PkgID, p.Name)
			first := c.byKey[key]
			if first == nil {
				c.byKey[key] = p
				c.set.paths = append(c.set.paths, p)
				c.set.labels[p] = ast.Label(refs, f.PkgID, p.Name)
				continue
			}
			for _, at := range []*Path{first, p} {
				if !reported[at] {
					reported[at] = true
					c.fail(at.file, at.Pos, resolver.ErrPathDuplicate, p.Name, "path %s is declared more than once in its package", p.Name)
				}
			}
		}
	}
	for _, p := range all { // a duplicate's body is checked too
		c.flatten(p, nil)
	}
	return c.set, c.errs
}

type checker struct {
	design *ast.File
	ids    *stmtid.Index
	pkgOf  map[string]string // a kept package's import path → its identity
	defs   map[string]*ast.WorkflowDef
	byKey  map[string]*Path
	done   map[*Path]bool
	set    *Set
	errs   []*resolver.ResolveError
}

func (c *checker) fail(f *File, at ast.Pos, kind resolver.ErrorKind, name, format string, args ...any) {
	c.errs = append(c.errs, &resolver.ResolveError{Msg: fmt.Sprintf(format, args...), Line: at.Line, Column: at.Column, Kind: kind, Name: name, File: f.SourceFile})
}

// reach is where a qualifier leads.
type reach int

const (
	inRun    reach = iota // a package in the run, f's own for none
	external              // an import whose package is not in the run
	unbound               // no import binds it
)

// pkg is the identity of the package qualifier q names in f, and where it
// leads.
func (c *checker) pkg(f *File, q string) (string, reach) {
	if q == "" {
		return f.PkgID, inRun
	}
	for _, imp := range f.Header.Imports {
		name := imp.Alias
		if name == "" {
			name = module.AssumedName(imp.Path)
		}
		if name == q {
			if c.set.used[f.PkgID] == nil {
				c.set.used[f.PkgID] = map[string]bool{}
			}
			c.set.used[f.PkgID][q] = true
			if id, ok := c.pkgOf[imp.Path]; ok {
				return id, inRun
			}
			return "", external
		}
	}
	return "", unbound
}

// flatten fills p.Answers: its composes' answers, then its own. along holds
// the paths being flattened, to catch a cycle.
func (c *checker) flatten(p *Path, along []*Path) {
	if c.done[p] {
		return
	}
	if slices.Contains(along, p) {
		c.fail(p.file, p.Pos, resolver.ErrPathComposeCycle, p.Name, "path %s composes itself", p.Name)
		c.done[p] = true
		return
	}
	along = append(along, p)
	for _, r := range p.composes {
		id, at := c.pkg(p.file, r.qualifier)
		q := c.byKey[ast.QualifiedName(id, r.name)]
		switch {
		case at == external:
			c.fail(p.file, r.Pos, resolver.ErrPathComposeExternal, r.String(), "cannot compose %s: its package is not in the run", r)
			continue
		case at == unbound:
			c.fail(p.file, r.Pos, resolver.ErrPathUndefined, r.String(), "no import binds %s, so no path %s to compose", r.qualifier, r)
			continue
		case q == nil:
			c.fail(p.file, r.Pos, resolver.ErrPathUndefined, r.String(), "no path %s to compose", r)
			continue
		}
		c.flatten(q, along)
		p.composed = append(p.composed, q)
		for _, a := range q.Answers {
			a.Depth++
			p.Answers = append(p.Answers, a)
		}
	}
	if c.done[p] { // a cycle through p was reported below it
		return
	}
	outside := map[string]bool{}
	for _, l := range p.lanes {
		if l.outside {
			outside[l.name] = true
		}
	}
	for _, l := range p.lanes {
		if l.outside {
			continue
		}
		id, at := c.pkg(p.file, l.qualifier)
		wf := c.defs[ast.QualifiedName(id, l.name)]
		switch {
		case at == external:
			if len(l.sels) > 0 {
				c.errs = append(c.errs, &resolver.ResolveError{Msg: fmt.Sprintf("%s's package is not in the run, so the lines under it answer nothing", l.ref), Severity: "warning",
					Line: l.Line, Column: l.Column, Kind: resolver.ErrPathExternalLane, Name: l.ref.String(), File: p.file.SourceFile})
			}
			continue
		case at == unbound:
			c.fail(p.file, l.Pos, resolver.ErrPathUndefinedLane, l.ref.String(), "no import binds %s, so lane %s names no workflow", l.qualifier, l.ref)
			continue
		case wf == nil:
			c.fail(p.file, l.Pos, resolver.ErrPathUndefinedLane, l.ref.String(), "lane %s names no workflow in the run", l.ref)
			continue
		}
		w := &walker{checker: c, path: p, wf: wf, outside: outside,
			counts: map[*ast.ForStmt]*int{},
			def:    graph.DefKey(graph.KindWorkflow, ast.QualifiedName(ast.PackageIDOf(wf, c.design), wf.Name))}
		w.walk(l.sels, nil, nil, nil)
	}
	c.done[p] = true
}

// walker resolves one lane's selectors.
type walker struct {
	*checker
	path    *Path
	wf      *ast.WorkflowDef
	def     string
	outside map[string]bool
	counts  map[*ast.ForStmt]*int // the passes each for's selector writes
}

func (w *walker) answer(a Answer) { w.path.Answers = append(w.path.Answers, a) }

func (w *walker) misplaced(s *selector, format string, args ...any) {
	w.fail(w.path.file, s.Pos, resolver.ErrPathMisplacedAnswer, "", format, args...)
}

// walk resolves sels, which sit under the heads prefix (the statement at, nil
// at a lane's top) on the passes scope names.
func (w *walker) walk(sels []*selector, prefix []stmtid.Segment, at ast.Statement, scope []Pass) {
	for _, s := range sels {
		switch s.kind {
		case passSel:
			f, ok := at.(*ast.ForStmt)
			if !ok {
				w.misplaced(s, "`pass` scopes the passes of a for, and sits under one")
				continue
			}
			w.walk(s.kids, prefix, at, append(slices.Clip(scope), Pass{f, s.passes}))
		case arrivesSel:
			f, ok := at.(*ast.ForStmt)
			input := w.input(s.input)
			switch {
			case !ok:
				w.misplaced(s, "`arrives … at pass n` counts the passes of a for, and sits under one")
			case input == "":
				w.fail(w.path.file, s.Pos, resolver.ErrPathUndefined, s.input, "%s has no signal or update %s", w.wf.Name, s.input)
			case w.counts[f] != nil && s.passes[0] > *w.counts[f]:
				w.misplaced(s, "`arrives %s at pass %d` is past the %d passes the for runs", s.input, s.passes[0], *w.counts[f])
			default:
				w.answer(Answer{Kind: Arrive, Stmt: f, Scope: append(slices.Clip(scope), Pass{f, s.passes}), Input: input})
			}
		case occurSel:
			switch {
			case at == nil:
				w.misplaced(s, "an occur sits under the statement it follows")
			case !w.outside[s.lane]:
				w.fail(w.path.file, s.Pos, resolver.ErrPathUndefined, s.lane, "no outside lane %s in path %s", s.lane, w.path.Name)
			default:
				w.answer(Answer{Kind: Occur, Stmt: at, Scope: scope, Lane: s.lane, Label: s.label})
			}
		case headSel:
			w.head(s, prefix, at, scope)
		}
	}
}

// head resolves one head and answers what selecting it answers.
func (w *walker) head(s *selector, prefix []stmtid.Segment, at ast.Statement, scope []Pass) {
	seg, parsed, err := stmtid.Selector(s.head)
	if err != nil {
		w.misplaced(s, "%v", err)
		return
	}
	unparsed := ""
	if !parsed {
		unparsed = " (it parses as no statement, so it compares as written)"
	}
	path := append(slices.Clip(prefix), seg)
	if seg.Head == "else" && seg.Nth == 0 {
		switch at.(type) {
		case *ast.IfStmt: // answered by the if
		case *ast.SwitchBlock:
			w.answer(Answer{Kind: Take, Stmt: at, Scope: scope, Else: true})
		default:
			w.misplaced(s, "`else` sits under an if or a switch")
			return
		}
		w.walk(s.kids, path, at, scope)
		return
	}
	r := w.ids.Resolve(stmtid.ID{Def: w.def, Path: path})
	switch r.Fault {
	case stmtid.Missing:
		w.fail(w.path.file, s.Pos, resolver.ErrPathStaleHead, seg.Head, "%s is not in %s%s; nearest surviving ancestor: %s", seg, w.wf.Name, unparsed, w.nearest(r.Nearest))
		return
	case stmtid.Ambiguous:
		w.fail(w.path.file, s.Pos, resolver.ErrPathAmbiguousHead, seg.Head, "%s names more than one statement under %s; add @n", seg, w.nearest(r.Nearest))
		return
	}
	if s.count >= 0 {
		if f, ok := r.Stmt.(*ast.ForStmt); ok {
			w.answer(Answer{Kind: Loop, Stmt: f, Scope: scope, Passes: s.count})
			w.counts[f] = &s.count
		} else {
			w.misplaced(s, "`: n` counts a for's passes; %s is not a for", seg.Head)
		}
	}
	switch stmt := r.Stmt.(type) {
	case *ast.IfStmt:
		els := slices.ContainsFunc(s.kids, func(k *selector) bool { return k.kind == headSel && k.head == "else" })
		w.answer(Answer{Kind: Take, Stmt: stmt, Scope: scope, Else: els})
	case *ast.SwitchCase, *ast.AwaitOneCase:
		w.answer(Answer{Kind: Take, Stmt: at, Scope: scope, Case: stmt})
	}
	w.walk(s.kids, path, r.Stmt, scope)
}

// input is the arrival key of wf's signal or update name, or "".
func (w *walker) input(name string) string {
	for _, h := range w.wf.Signals {
		if h.Name == name {
			return "signal " + name
		}
	}
	for _, h := range w.wf.Updates {
		if h.Name == name {
			return "update " + name
		}
	}
	return ""
}

// nearest names a node a stale head stops at: a statement by its head and
// line, else the workflow's body.
func (w *walker) nearest(n ast.Node) string {
	if s, ok := n.(ast.Statement); ok {
		if id, ok := w.ids.Of(s); ok && len(id.Path) > 0 {
			return fmt.Sprintf("%s (%s:%d)", id.Path[len(id.Path)-1], w.wf.SourceFile, s.NodeLine())
		}
	}
	return "the body of " + w.wf.Name
}
