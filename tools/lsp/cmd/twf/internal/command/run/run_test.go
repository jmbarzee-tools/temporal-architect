package run_test

import (
	"bytes"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"testing"

	"github.com/spf13/cobra"

	"github.com/jmbarzee/temporal-architect/tools/lsp/cmd/twf/internal/clitest"
	"github.com/jmbarzee/temporal-architect/tools/lsp/cmd/twf/internal/cmdutil"
	runcmd "github.com/jmbarzee/temporal-architect/tools/lsp/cmd/twf/internal/command/run"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/execution"
)

const design = "../../../../../parser/designed/testdata/signalled-never-started"

var update = flag.Bool("update", false, "rewrite testdata/*.execution.json")

func runRun(args ...string) (string, int) {
	root := &cobra.Command{Use: "twf"}
	root.AddCommand(runcmd.New())
	root.SetArgs(append([]string{"run"}, args...))
	var code int
	out, _ := clitest.CaptureStdout(func() { code = cmdutil.Exec(root) })
	return out, code
}

func TestRun_PrintsThePayloadWithItsExecution(t *testing.T) {
	out, code := runRun("Root", design)
	if code != 0 {
		t.Fatalf("exit code = %d, want 0", code)
	}
	var p struct {
		AST       map[string]any       `json:"ast"`
		Graph     map[string]any       `json:"parserGraph"`
		Execution *execution.Execution `json:"execution"`
	}
	if err := json.Unmarshal([]byte(out), &p); err != nil {
		t.Fatalf("unmarshal: %v\n%s", err, out)
	}
	if p.AST == nil || p.Graph == nil || p.Execution == nil || len(p.Execution.Lanes) != 2 {
		t.Errorf("payload = %s, want ast, parserGraph and an execution of two lanes", out)
	}
}

func TestRun_Fails(t *testing.T) {
	for _, args := range [][]string{{"Nope", design}, {"Root"}} {
		if _, code := runRun(args...); code == 0 {
			t.Errorf("run %v: exit code 0, want non-zero", args)
		}
	}
}

// Each reference design's committed path reproduces its run:
// testdata/<design>.execution.json.
func TestRun_ReferencePaths(t *testing.T) {
	for design, args := range map[string][]string{
		"agent-sandbox": {"Agent", "--path", "agent.TwoTurns"},
		"spot-training": {"Training", "--path", "training.OneJob"},
	} {
		t.Run(design, func(t *testing.T) {
			out, code := runRun(append(args, "../../../../../../visualizer/src/tree/designs/"+design)...)
			if code != 0 {
				t.Fatalf("exit code = %d, want 0", code)
			}
			var p struct {
				Execution *execution.Execution `json:"execution"`
			}
			if err := json.Unmarshal([]byte(out), &p); err != nil {
				t.Fatalf("unmarshal: %v\n%s", err, out)
			}
			for _, err := range execution.Check(p.Execution) {
				t.Error(err)
			}
			got, _ := json.MarshalIndent(p.Execution, "", "  ")
			got = append(got, '\n')
			golden := filepath.Join("testdata", design+".execution.json")
			if *update {
				if err := os.WriteFile(golden, got, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			if want, err := os.ReadFile(golden); err != nil || !bytes.Equal(got, want) {
				t.Errorf("execution differs from %s (go test -update rewrites it): %v", golden, err)
			}
		})
	}
}

func TestRun_UnknownPath(t *testing.T) {
	if _, code := runRun("Root", "--path", "Nope", design); code == 0 {
		t.Error("exit code 0, want non-zero for a path no input holds")
	}
}

// An error in a .twfp fails only a run along a path from that file, its own
// or one it composes, transitively.
func TestRun_PathFileErrors(t *testing.T) {
	dir := t.TempDir()
	for name, text := range map[string]string{
		"design.twf": "workflow Root():\n\tsignal Go():\n\t\tpass\n\n\tawait one:\n\t\tsignal Go:\n\t\t\tclose complete\n\t\ttimer(1h):\n\t\t\tclose complete\n\nworker w:\n\tworkflow Root\n\nnamespace n:\n\tworker w\n\t\toptions:\n\t\t\ttask_queue: \"q\"\n",
		"good.twfp":  "path Wait\n\tworkflow Root\n\t\tawait one:\n\t\t\tsignal Go\n",
		"bad.twfp":   "path Broken\n\tworkflow Root\n\t\tif (nothing)\n",
		"mid.twfp":   "path Mid\n\tcompose Broken\n",
		"top.twfp":   "path Top\n\tcompose Mid\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		args []string
		code int
	}{
		{[]string{"Root", dir}, 0},
		{[]string{"Root", "--path", "Wait", dir}, 0},
		{[]string{"Root", "--path", "Broken", dir}, 1},
		{[]string{"Root", "--path", "Top", dir}, 1},
	} {
		if _, code := runRun(c.args...); code != c.code {
			t.Errorf("run %v: exit code %d, want %d", c.args[:len(c.args)-1], code, c.code)
		}
	}
}
