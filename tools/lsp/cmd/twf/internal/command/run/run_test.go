package run_test

import (
	"encoding/json"
	"testing"

	"github.com/spf13/cobra"

	"github.com/jmbarzee/temporal-architect/tools/lsp/cmd/twf/internal/clitest"
	"github.com/jmbarzee/temporal-architect/tools/lsp/cmd/twf/internal/cmdutil"
	runcmd "github.com/jmbarzee/temporal-architect/tools/lsp/cmd/twf/internal/command/run"
	"github.com/jmbarzee/temporal-architect/tools/lsp/parser/execution"
)

const design = "../../../../../parser/designed/testdata/signalled-never-started"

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
