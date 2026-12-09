package paths_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/paths"
	"github.com/jmbarzee/temporal-architect/tools/lsp/pipeline"
)

// design is two packages: a holds A, b holds B, which A starts.
var design = []pipeline.Source{
	{Name: "a.twf", Module: "example.com/m", Dir: "a", Content: `package a

import "example.com/m/b"

workflow A(c: C):
	signal Go():
		pass

	x = 1
	x = 1
	if (c):
		workflow b.B()
	for:
		await signal Go
		if (c.done):
			break
	await one:
		timer(1h):
			close complete
		timer(2h):
			close complete
`},
	{Name: "b.twf", Module: "example.com/m", Dir: "b", Content: `package b

workflow B():
	switch (x):
		case 1:
			close complete
	close complete
`},
}

// check runs design with the .twfp files given, as name → [dir, text], and
// returns each diagnostic as "file:line CODE".
func check(t *testing.T, files ...[3]string) (pipeline.Result, []string) {
	t.Helper()
	sources := slices.Clone(design)
	for _, f := range files {
		sources = append(sources, pipeline.Source{Name: f[0], Module: "example.com/m", Dir: f[1], Content: f[2]})
	}
	res, err := pipeline.ParseSources(pipeline.Request{Virtual: sources})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range res.Diagnostics {
		got = append(got, fmt.Sprintf("%s:%d %s", d.Site.File, d.Site.Line, d.Code))
	}
	return res, got
}

func TestCheck(t *testing.T) {
	for name, c := range map[string]struct {
		files [][3]string
		want  []string
	}{
		"clean, across packages": {[][3]string{
			{"a.twfp", "a", "package a\n\nimport \"example.com/m/b\"\n\npath P\n\tcompose b.Q\n\tworkflow A\n\t\tif (c)\n\t\tfor: 2\n\t\t\tpass 2:\n\t\t\t\tif (c.done)\n\t\t\tarrives Go at pass 1\n\t\tawait one:\n\t\t\ttimer(2h)\n"},
			{"b.twfp", "b", "package b\n\npath Q\n\tworkflow B\n\t\tswitch (x):\n\t\t\tcase 1\n"},
		}, nil},
		"a duplicate, at both": {[][3]string{
			{"a.twfp", "a", "package a\n\npath P\n\tworkflow A\n"},
			{"a2.twfp", "a", "package a\n\npath P\n\tworkflow A\n"},
		}, []string{"a.twfp:3 PATH_DUPLICATE", "a2.twfp:3 PATH_DUPLICATE"}},
		"one name in two packages": {[][3]string{
			{"a.twfp", "a", "package a\n\npath P\n\tworkflow A\n"},
			{"b.twfp", "b", "package b\n\npath P\n\tworkflow B\n"},
		}, nil},
		"composes": {[][3]string{
			{"a.twfp", "a", "package a\n\nimport \"other.org/x\"\n\npath P\n\tcompose x.Q\n\tcompose Nope\n\tcompose P\n\tcompose y.Q\n"},
		}, []string{"a.twfp:3 UNRESOLVED_IMPORT", "a.twfp:5 PATH_COMPOSE_CYCLE", "a.twfp:6 PATH_COMPOSE_EXTERNAL", "a.twfp:7 PATH_UNDEFINED", "a.twfp:9 PATH_UNDEFINED"}},
		"a package of paths alone is composable": {[][3]string{
			{"a.twfp", "a", "package a\n\nimport \"example.com/m/lib\"\n\npath P\n\tcompose lib.Q\n"},
			{"lib.twfp", "lib", "package lib\n\npath Q\n\tworkflow Nowhere\n"},
		}, []string{"lib.twfp:4 PATH_UNDEFINED_LANE"}},
		"lanes": {[][3]string{
			{"a.twfp", "a", "package a\n\nimport \"other.org/x\"\n\npath P\n\tworkflow x.Far\n\t\tanything at all\n\tworkflow x.Quiet\n\tworkflow Nowhere\n\tworkflow y.A\n"},
		}, []string{"a.twfp:3 UNRESOLVED_IMPORT", "a.twfp:6 PATH_EXTERNAL_LANE", "a.twfp:9 PATH_UNDEFINED_LANE", "a.twfp:10 PATH_UNDEFINED_LANE"}},
		"an import only a path names is used": {[][3]string{
			{"b.twfp", "b", "package b\n\nimport \"example.com/m/a\"\n\npath Q\n\tworkflow a.A\n"},
		}, nil},
		"an import nothing names is unused": {[][3]string{
			{"b.twfp", "b", "package b\n\nimport \"example.com/m/a\"\n\npath Q\n\tworkflow B\n"},
		}, []string{"b.twfp:3 UNUSED_IMPORT"}},
		"stale, ambiguous, misplaced": {[][3]string{
			{"a.twfp", "a", "package a\n\npath P\n\toutside Batch\n\tworkflow A\n\t\tif (d)\n\t\tx = 1\n\t\tawait one:\n\t\t\tpass 1:\n\t\t\t\ttimer(1h)\n\t\tocc\n\t\tfor:\n\t\t\toccur Bach \"x\"\n\t\t\tarrives Stop at pass 1\n\t\tfor: 2\n\t\t\tarrives Go at pass 3\n"},
		}, []string{"a.twfp:6 PATH_STALE_HEAD", "a.twfp:7 PATH_AMBIGUOUS_HEAD", "a.twfp:9 PATH_MISPLACED_ANSWER", "a.twfp:11 PATH_STALE_HEAD", "a.twfp:13 PATH_UNDEFINED", "a.twfp:14 PATH_UNDEFINED", "a.twfp:16 PATH_MISPLACED_ANSWER"}},
		"syntax": {[][3]string{
			{"a.twfp", "a", "package a\n\nworkflow W():\n\tclose complete\n\npath P\n\tworkflow A\n\t\tfor: x\n\t\tpass 1\n\t\tattempt 1: failed\n\t\tif (c)\n\t\t\tfor\n\tstray\nP2\n"},
		}, []string{"a.twfp:3 SYNTAX", "a.twfp:8 SYNTAX", "a.twfp:9 SYNTAX", "a.twfp:10 SYNTAX", "a.twfp:11 SYNTAX", "a.twfp:13 SYNTAX", "a.twfp:14 SYNTAX"}},
	} {
		t.Run(name, func(t *testing.T) {
			if _, got := check(t, c.files...); !slices.Equal(got, c.want) {
				t.Errorf("diagnostics = %q, want %q", got, c.want)
			}
		})
	}
}

// A path composes another's answers first, each a compose deeper, so its own
// override them whatever their scope; Find takes Name or pkg.Name.
func TestFind(t *testing.T) {
	res, got := check(t,
		[3]string{"a.twfp", "a", "package a\n\nimport \"example.com/m/b\"\n\npath P\n\tcompose b.P\n\tworkflow A\n\t\tif (c)\n"},
		[3]string{"b.twfp", "b", "package b\n\npath P\n\tworkflow B\n\t\tswitch (x):\n\t\t\tcase 1\n"},
	)
	if got != nil {
		t.Fatal(got)
	}
	p, err := res.Paths.Find("a.P")
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Answers) != 2 || p.Answers[0].Case == nil || p.Answers[0].Depth != 1 || p.Answers[1].Kind != paths.Take || p.Answers[1].Else || p.Answers[1].Depth != 0 {
		t.Errorf("answers = %+v, want b.P's case then a's if taken", p.Answers)
	}
	if _, err := res.Paths.Find("P"); err == nil {
		t.Error("Find(P) = nil error, want one: two packages hold P")
	}
}
