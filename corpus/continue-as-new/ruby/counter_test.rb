# frozen_string_literal: true

require 'minitest/autorun'
require 'temporalio/testing'
require_relative 'worker'

module ContinueAsNew
  class CounterTest < Minitest::Test
    def with_env(&)
      Temporalio::Testing::WorkflowEnvironment.start_time_skipping(&)
    end

    def test_counter_completes_at_the_limit
      with_env do |env|
        ContinueAsNew.counter_types(env.client).run do
          assert_equal 3, env.client.execute_workflow(Counter, 2, 3, id: 'counter-1', task_queue: COUNTERS_TASK_QUEUE)
        end
      end
    end

    def test_counter_continues_as_new_below_it
      with_env do |env|
        ContinueAsNew.counter_types(env.client).run do
          h = env.client.start_workflow(Counter, 0, 3, id: 'counter-2', task_queue: COUNTERS_TASK_QUEUE)
          assert_equal 3, h.result # follows the chain of runs
          first = env.client.workflow_handle(h.id, run_id: h.first_execution_run_id)
          assert_equal Temporalio::Client::WorkflowExecutionStatus::CONTINUED_AS_NEW, first.describe.status
        end
      end
    end

    def test_counter_successor_is_a_linked_run_of_the_same_workflow
      with_env do |env|
        ContinueAsNew.counter_types(env.client).run do
          h = env.client.start_workflow(Counter, 2, 4, id: 'counter-3', task_queue: COUNTERS_TASK_QUEUE)
          h.result
          first = env.client.workflow_handle(h.id, run_id: h.first_execution_run_id)
          second = env.client.workflow_handle(h.id) # no run ID: the current run
          described = second.describe
          successor = described.run_id
          assert_equal h.id, described.id
          refute_equal h.first_execution_run_id, successor
          started = second.fetch_history.events.first.workflow_execution_started_event_attributes
          assert_equal h.first_execution_run_id, started.continued_execution_run_id
          closed = first.fetch_history.events.last.workflow_execution_continued_as_new_event_attributes
          assert_equal successor, closed.new_execution_run_id
        end
      end
    end
  end
end
