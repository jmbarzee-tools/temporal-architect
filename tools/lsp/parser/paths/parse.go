// Package paths reads and checks named paths (spec 16): `.twfp` files that
// answer the choices a design leaves to input, so `twf run` derives the one
// execution an author means rather than the unaided default.
//
// A `.twfp` is a package file: a `package` clause and imports, as a `.twf`
// has, then `path` blocks. Parse reads one file; Check resolves every file of
// a run against its merged design.
package paths

import (
	"fmt"
	"strconv"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/lexer"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/parser"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/token"
)

// File is one `.twfp`. SourceFile and PkgID are stamped by whoever places it
// in a run, as ast.Stamp stamps a `.twf`'s definitions.
type File struct {
	Header     *ast.File // the package clause and imports
	SourceFile string
	PkgID      string

	paths []*Path
}

// Path is one named path. Answers is filled by Check: the paths it composes
// first, then its own, so its own override theirs.
type Path struct {
	ast.Pos
	Name    string
	Answers []Answer

	file     *File
	composes []ref
	composed []*Path // what composes resolved to
	lanes    []*lane
}

// SourceFile is the file p is declared in.
func (p *Path) SourceFile() string { return p.file.SourceFile }

// Files are the files p's answers come from: its own and, transitively,
// those of every path it composes.
func (p *Path) Files() map[string]bool {
	files, seen := map[string]bool{}, map[*Path]bool{}
	var add func(*Path)
	add = func(q *Path) {
		if seen[q] {
			return
		}
		seen[q] = true
		files[q.file.SourceFile] = true
		for _, c := range q.composed {
			add(c)
		}
	}
	add(p)
	return files
}

// ref is a name as written, `Name` or `q.Name`.
type ref struct {
	ast.Pos
	qualifier, name string
}

func (r ref) String() string {
	if r.qualifier == "" {
		return r.name
	}
	return r.qualifier + "." + r.name
}

// lane is a `workflow` lane and its selectors, or an `outside` lane.
type lane struct {
	ref
	outside bool
	sels    []*selector
}

// selector is one line under a lane: a head, a pass scope, an arrival or an
// occur.
type selector struct {
	ast.Pos
	kind   selKind
	head   string // a head's text, without its ':' or answer
	count  int    // a head's `: n`, or -1
	passes []int  // a pass scope's passes, or an arrival's one
	input  string // an arrival's input
	lane   string // an occur's lane
	label  string // what occurred
	kids   []*selector
}

type selKind int

const (
	headSel selKind = iota
	passSel
	arrivesSel
	occurSel
)

// line is one source line's tokens and the lines indented under it.
type line struct {
	toks []token.Token
	kids []*line
}

// Parse reads a `.twfp`. The header, everything before the first `path`, is
// read by the design's parser; the paths by this one.
func Parse(src string) (*File, []*parser.ParseError) {
	toks := lexer.New(src).AllTokens()
	body := len(src)
	for i, t := range toks {
		if t.Type == token.IDENT && t.Literal == "path" && t.Column == 1 && (i == 0 || toks[i-1].Type == token.NEWLINE || toks[i-1].Type == token.DEDENT) {
			body = t.Offset
			break
		}
	}
	header, errs := parser.ParseFileAll(src[:body])
	p := &reader{src: src, errs: errs}
	f := &File{Header: header}
	for _, d := range header.Definitions {
		p.fail(token.Token{Line: d.NodeLine(), Column: d.NodeColumn()}, "a path file holds a package clause, imports and paths; definitions belong in a .twf")
	}
	header.Definitions = nil
	for _, l := range lines(toks, body) {
		if pa := p.path(l); pa != nil {
			pa.file = f
			f.paths = append(f.paths, pa)
		}
	}
	return f, p.errs
}

// lines groups the tokens from offset from into lines nested by indentation,
// dropping comments.
func lines(toks []token.Token, from int) []*line {
	root := &line{}
	stack := []*line{root}
	var cur *line
	for _, t := range toks {
		if t.Type == token.EOF || t.Offset < from {
			continue
		}
		switch t.Type {
		case token.COMMENT, token.TRAILING_COMMENT:
		case token.NEWLINE:
			cur = nil
		case token.INDENT:
			if parent := stack[len(stack)-1]; len(parent.kids) > 0 {
				stack = append(stack, parent.kids[len(parent.kids)-1])
			}
		case token.DEDENT:
			if len(stack) > 1 {
				stack = stack[:len(stack)-1]
			}
		default:
			if cur == nil {
				cur = &line{}
				parent := stack[len(stack)-1]
				parent.kids = append(parent.kids, cur)
			}
			cur.toks = append(cur.toks, t)
		}
	}
	return root.kids
}

type reader struct {
	src  string
	errs []*parser.ParseError
}

func (p *reader) fail(t token.Token, format string, args ...any) {
	p.errs = append(p.errs, &parser.ParseError{Msg: fmt.Sprintf(format, args...), Line: t.Line, Column: t.Column})
}

func pos(t token.Token) ast.Pos { return ast.Pos{Line: t.Line, Column: t.Column} }

// is reports whether toks spell words: a word is a token's literal, or its
// type's name for a token with none.
func is(toks []token.Token, words ...string) bool {
	if len(toks) != len(words) {
		return false
	}
	for i, w := range words {
		if lit(toks[i]) != w {
			return false
		}
	}
	return true
}

func lit(t token.Token) string {
	switch t.Type {
	case token.COLON:
		return ":"
	case token.DOT:
		return "."
	case token.COMMA:
		return ","
	case token.IDENT, token.NUMBER:
		return t.Literal
	}
	if t.Type.IsKeyword() {
		return t.Literal
	}
	return t.Type.String()
}

// path reads `path Name` and the lines under it.
func (p *reader) path(l *line) *Path {
	t := l.toks
	if len(t) != 2 || lit(t[0]) != "path" || t[1].Type != token.IDENT {
		p.fail(t[0], "expected `path Name` at top level")
		return nil
	}
	pa := &Path{Pos: pos(t[0]), Name: t[1].Literal}
	for _, k := range l.kids {
		kt := k.toks
		switch lit(kt[0]) {
		case "compose":
			r, ok := p.ref(kt[1:])
			if !ok || len(k.kids) > 0 {
				p.fail(kt[0], "expected `compose Name` or `compose pkg.Name`")
				continue
			}
			pa.composes = append(pa.composes, r)
		case "workflow":
			r, ok := p.ref(kt[1:])
			if !ok {
				p.fail(kt[0], "expected `workflow Name` or `workflow pkg.Name`")
				continue
			}
			pa.lanes = append(pa.lanes, &lane{ref: r, sels: p.selectors(k.kids)})
		case "outside":
			if len(kt) != 2 || kt[1].Type != token.IDENT || len(k.kids) > 0 {
				p.fail(kt[0], "expected `outside Name`; its events are written where they occur, as `occur Name \"what\"`")
				continue
			}
			pa.lanes = append(pa.lanes, &lane{ref: ref{Pos: pos(kt[1]), name: kt[1].Literal}, outside: true})
		default:
			p.fail(kt[0], "expected `compose`, `workflow` or `outside` in a path")
		}
	}
	return pa
}

// ref reads `Name` or `q.Name`.
func (p *reader) ref(t []token.Token) (ref, bool) {
	switch {
	case len(t) == 1 && t[0].Type == token.IDENT:
		return ref{Pos: pos(t[0]), name: t[0].Literal}, true
	case len(t) == 3 && t[0].Type == token.IDENT && t[1].Type == token.DOT && t[2].Type == token.IDENT:
		return ref{Pos: pos(t[0]), qualifier: t[0].Literal, name: t[2].Literal}, true
	}
	return ref{}, false
}

func (p *reader) selectors(ls []*line) []*selector {
	var out []*selector
	for _, l := range ls {
		if s := p.selector(l); s != nil {
			out = append(out, s)
		}
	}
	return out
}

// selector reads one line under a lane.
func (p *reader) selector(l *line) *selector {
	t := l.toks
	s := &selector{Pos: pos(t[0]), count: -1}
	switch {
	case lit(t[0]) == "pass" && len(t) > 1 && t[1].Type == token.NUMBER:
		passes, ok := numbers(t[1 : len(t)-1])
		if !ok || t[len(t)-1].Type != token.COLON || len(l.kids) == 0 {
			p.fail(t[0], "expected `pass n, m:` with lines under it")
			return nil
		}
		s.kind, s.passes = passSel, passes
	case lit(t[0]) == "arrives":
		n, ok := number(t[len(t)-1])
		if len(t) != 5 || t[1].Type != token.IDENT || !is(t[2:4], "at", "pass") || !ok || len(l.kids) > 0 {
			p.fail(t[0], "expected `arrives Input at pass n`")
			return nil
		}
		s.kind, s.input, s.passes = arrivesSel, t[1].Literal, []int{n}
		return s
	case lit(t[0]) == "occur":
		if len(t) != 3 || t[1].Type != token.IDENT || t[2].Type != token.STRING || len(l.kids) > 0 {
			p.fail(t[0], "expected `occur Lane \"what\"`")
			return nil
		}
		s.kind, s.lane, s.label = occurSel, t[1].Literal, t[2].Literal
		return s
	case lit(t[0]) == "attempt" && len(t) > 1 && t[1].Type == token.NUMBER:
		p.fail(t[0], "`attempt n: reason` is reserved for a call's outcome and not answered yet")
		return nil
	default:
		end := len(t)
		switch n := len(t); {
		case n > 2 && t[n-2].Type == token.COLON && t[n-1].Type == token.NUMBER:
			c, ok := number(t[n-1])
			if !ok {
				p.fail(t[n-1], "a pass count is a whole number")
				return nil
			}
			s.count, end = c, n-2
		case t[n-1].Type == token.COLON:
			end = n - 1
		case len(l.kids) > 0:
			p.fail(t[n-1], "a head with lines under it ends in ':'")
			return nil
		}
		if end == 0 {
			p.fail(t[0], "expected a statement head")
			return nil
		}
		for _, x := range t[:end] {
			if x.Type == token.COLON {
				p.fail(x, "a head ends at its ':'; what follows it is a pass count")
				return nil
			}
		}
		s.head = p.src[t[0].Offset:t[end-1].End]
	}
	s.kids = p.selectors(l.kids)
	return s
}

// numbers reads `n, m, …`.
func numbers(t []token.Token) ([]int, bool) {
	var out []int
	for i, x := range t {
		if i%2 == 1 {
			if x.Type != token.COMMA {
				return nil, false
			}
			continue
		}
		n, ok := number(x)
		if !ok {
			return nil, false
		}
		out = append(out, n)
	}
	return out, len(out) > 0 && len(t)%2 == 1
}

func number(t token.Token) (int, bool) {
	n, err := strconv.Atoi(t.Literal)
	return n, t.Type == token.NUMBER && err == nil && n >= 0
}
