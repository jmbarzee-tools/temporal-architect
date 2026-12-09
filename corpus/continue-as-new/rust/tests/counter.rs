use corpus_continue_as_new::{
    COUNTERS_TASK_QUEUE,
    counter::{Counter, CounterActivities},
    counter_types,
};
use corpus_testkit::{Env, local};
use temporalio_client::{
    UntypedWorkflow, WorkflowDescribeOptions, WorkflowFetchHistoryOptions, WorkflowGetResultOptions,
    WorkflowStartOptions,
};
use temporalio_common::{
    data_converters::MultiArgs2,
    protos::temporal::api::{enums::v1::EventType, history::v1::history_event::Attributes},
};

#[tokio::test(flavor = "multi_thread")]
async fn counter_completes_at_the_limit() {
    local(async {
        let env = Env::start().await;
        let w = env.worker(counter_types(CounterActivities).unwrap());
        let h = env
            .client
            .start_workflow(
                Counter::run,
                MultiArgs2(2, 3),
                WorkflowStartOptions::new(COUNTERS_TASK_QUEUE, "counter-1").build(),
            )
            .await
            .unwrap();
        assert_eq!(
            env.skipping(h.get_result(WorkflowGetResultOptions::default()))
                .await
                .unwrap(),
            3
        );
        w.stop().await;
        env.shutdown().await;
    })
    .await
}

#[tokio::test(flavor = "multi_thread")]
async fn counter_continues_as_new_below_it() {
    local(async {
        let env = Env::start().await;
        let w = env.worker(counter_types(CounterActivities).unwrap());
        let h = env
            .client
            .start_workflow(
                Counter::run,
                MultiArgs2(0, 3),
                WorkflowStartOptions::new(COUNTERS_TASK_QUEUE, "counter-2").build(),
            )
            .await
            .unwrap();
        // get_result follows the chain of runs to the last one's result.
        assert_eq!(
            env.skipping(h.get_result(WorkflowGetResultOptions::default()))
                .await
                .unwrap(),
            3
        );
        // The handle is bound to the first run, which continued as new.
        let first = h
            .fetch_history(WorkflowFetchHistoryOptions::default())
            .into_events()
            .await
            .unwrap();
        assert_eq!(
            first.last().unwrap().event_type(),
            EventType::WorkflowExecutionContinuedAsNew
        );
        w.stop().await;
        env.shutdown().await;
    })
    .await
}

#[tokio::test(flavor = "multi_thread")]
async fn counter_successor_is_a_linked_run_of_the_same_workflow() {
    local(async {
        let env = Env::start().await;
        let w = env.worker(counter_types(CounterActivities).unwrap());
        let h = env
            .client
            .start_workflow(
                Counter::run,
                MultiArgs2(2, 4),
                WorkflowStartOptions::new(COUNTERS_TASK_QUEUE, "counter-3").build(),
            )
            .await
            .unwrap();
        env.skipping(h.get_result(WorkflowGetResultOptions::default()))
            .await
            .unwrap();
        let first_run = h.run_id().unwrap();
        // No run ID: the current run.
        let second = env.client.get_workflow_handle::<UntypedWorkflow>("counter-3");
        let described = second
            .describe(WorkflowDescribeOptions::default())
            .await
            .unwrap();
        assert_eq!(described.id(), "counter-3");
        let successor = described.run_id().to_owned();
        assert_ne!(successor, first_run);
        let events = second
            .fetch_history(WorkflowFetchHistoryOptions::default())
            .into_events()
            .await
            .unwrap();
        let Some(Attributes::WorkflowExecutionStartedEventAttributes(started)) =
            &events[0].attributes
        else {
            panic!("the successor's history begins with its start");
        };
        assert_eq!(started.continued_execution_run_id, first_run);
        let events = h
            .fetch_history(WorkflowFetchHistoryOptions::default())
            .into_events()
            .await
            .unwrap();
        let Some(Attributes::WorkflowExecutionContinuedAsNewEventAttributes(closed)) =
            &events.last().unwrap().attributes
        else {
            panic!("the first run ends continued as new");
        };
        assert_eq!(closed.new_execution_run_id, successor);
        w.stop().await;
        env.shutdown().await;
    })
    .await
}
