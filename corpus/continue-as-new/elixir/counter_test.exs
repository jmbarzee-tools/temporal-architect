defmodule ContinueAsNew.CounterTest do
  use ExUnit.Case, async: false

  @tq "counters-test"
  # The server skips each run's timer(1m), and each continued run inherits the setting.
  @skip [time_skipping_config: %{enabled: true}]

  setup_all do
    # The workflow and activity workers share the default worker ID, built from the queue.
    {:ok, %{worker_id: id}} = ContinueAsNew.Workers.start_counter_types(@tq)

    on_exit(fn ->
      Corpus.Temporal.stop_worker(:workflow, id)
      Corpus.Temporal.stop_worker(:activity, id)
    end)
  end

  test "Counter completes at the limit" do
    assert 3 == @tq |> Corpus.Temporal.start_workflow("Counter", [2, 3], @skip) |> Corpus.Temporal.result()
  end

  test "Counter continues as new below it" do
    first = Corpus.Temporal.start_workflow(@tq, "Counter", [0, 3], @skip)
    assert 3 == Corpus.Temporal.result(first)
    {:ok, h} = TemporalSdk.get_workflow_history(Corpus.Temporal.cluster(), first)
    assert List.last(h).event_type == :EVENT_TYPE_WORKFLOW_EXECUTION_CONTINUED_AS_NEW
  end

  test "Counter successor is a linked run of the same workflow" do
    first = Corpus.Temporal.start_workflow(@tq, "Counter", [2, 4], @skip)
    assert 4 == Corpus.Temporal.result(first)
    {:ok, history} = TemporalSdk.get_workflow_history(Corpus.Temporal.cluster(), first)
    %{attributes: {:workflow_execution_continued_as_new_event_attributes, closed}} = List.last(history)
    successor = closed.new_execution_run_id
    refute successor in ["", nil]
    refute successor == first.run_id

    {:ok, [%{attributes: {:workflow_execution_started_event_attributes, started}} | _]} =
      TemporalSdk.get_workflow_history(Corpus.Temporal.cluster(), %{first | run_id: successor})

    assert started.continued_execution_run_id == first.run_id
  end
end
