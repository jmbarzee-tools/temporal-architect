package continueasnew

import (
	"context"
	"os/exec"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	enumspb "go.temporal.io/api/enums/v1"
	historypb "go.temporal.io/api/history/v1"
	"go.temporal.io/sdk/client"
	"go.temporal.io/sdk/testsuite"
	"go.temporal.io/sdk/worker"
)

// TestCounterSuccessorIsALinkedRunOfTheSameWorkflow runs against a dev server,
// unlike TestCounter: the in-memory environment has no runs to link. The dev
// server does not skip time, so each of the two runs waits out its 1m timer.
func TestCounterSuccessorIsALinkedRunOfTheSameWorkflow(t *testing.T) {
	opts := testsuite.DevServerOptions{}
	if path, err := exec.LookPath("temporal"); err == nil {
		opts.ExistingPath = path
	}
	// A download gets its own bound, apart from the test's.
	startCtx, cancelStart := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancelStart()
	server, err := testsuite.StartDevServer(startCtx, opts)
	require.NoError(t, err)
	defer server.Stop()
	c := server.Client()

	w := worker.New(c, "counters", worker.Options{})
	RegisterCounterTypes(w)
	require.NoError(t, w.Start())
	defer w.Stop()

	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	run, err := c.ExecuteWorkflow(ctx, client.StartWorkflowOptions{ID: "counter-3", TaskQueue: "counters"}, Counter, 2, 4)
	require.NoError(t, err)
	first := run.GetRunID() // before Get, which follows the chain of runs and rebinds the run
	require.NoError(t, run.Get(ctx, nil))

	current, err := c.DescribeWorkflowExecution(ctx, run.GetID(), "") // no run ID: the current run
	require.NoError(t, err)
	successor := current.WorkflowExecutionInfo.Execution.RunId
	require.Equal(t, run.GetID(), current.WorkflowExecutionInfo.Execution.WorkflowId)
	require.NotEqual(t, first, successor)

	started := runEvents(t, ctx, c, run.GetID(), successor)[0].GetWorkflowExecutionStartedEventAttributes()
	require.Equal(t, first, started.GetContinuedExecutionRunId())
	closed := runEvents(t, ctx, c, run.GetID(), first)
	last := closed[len(closed)-1].GetWorkflowExecutionContinuedAsNewEventAttributes()
	require.Equal(t, successor, last.GetNewExecutionRunId())
}

// runEvents is one run's history.
func runEvents(t *testing.T, ctx context.Context, c client.Client, id, runID string) []*historypb.HistoryEvent {
	var out []*historypb.HistoryEvent
	iter := c.GetWorkflowHistory(ctx, id, runID, false, enumspb.HISTORY_EVENT_FILTER_TYPE_ALL_EVENT)
	for iter.HasNext() {
		e, err := iter.Next()
		require.NoError(t, err)
		out = append(out, e)
	}
	return out
}
