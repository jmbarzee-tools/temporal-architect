package stmtid

import (
	"strings"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/ast"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/parser"
)

// Selector reads one segment as an author writes it, a head with an optional
// "@n": the head is parsed as a statement, or as an await one case, and
// rendered as Build renders it, so `-> (x)` reads as `-> x`. A head that
// parses as neither, `else` or an assignment, is kept as written, and parsed
// is false.
func Selector(s string) (seg Segment, parsed bool, err error) {
	if seg, err = parseSegment(s); err != nil {
		return seg, false, err
	}
	seg.Head, parsed = render(seg.Head)
	return seg, parsed, nil
}

// render is h as Build renders the statement or case it parses as, else h.
func render(h string) (string, bool) {
	for _, src := range []string{
		"\t" + h + "\n",
		"\t" + h + ":\n\t\tpass\n",
		"\tawait one:\n\t\t" + h + ":\n\t\t\tpass\n",
	} {
		f, errs := parser.ParseFileAll("workflow W():\n" + src)
		if len(errs) > 0 || len(f.Definitions) != 1 {
			continue
		}
		body := f.Definitions[0].(*ast.WorkflowDef).Body
		if len(body) != 1 {
			continue
		}
		s := body[0]
		if race, ok := s.(*ast.AwaitOneBlock); ok && strings.HasPrefix(src, "\tawait one:") {
			if len(race.Cases) != 1 {
				continue
			}
			s = race.Cases[0]
		}
		if _, raw := s.(*ast.RawStmt); !raw {
			return head(s), true
		}
	}
	return h, false
}
