module Main (main) where

import Counter
import Data.Foldable (toList)
import Data.Maybe (fromJust)
import Harness
import Lens.Family2 ((^.))
import Proto.Temporal.Api.Common.V1.Message_Fields qualified as Common
import Proto.Temporal.Api.History.V1.Message (HistoryEvent'Attributes (..))
import Proto.Temporal.Api.History.V1.Message_Fields qualified as History
import Proto.Temporal.Api.Workflow.V1.Message_Fields qualified as Workflow
import Temporal.Client qualified as C
import Temporal.Worker (ConfigM, setNamespace, setTaskQueue)
import Temporal.Workflow (RunId (..))
import Test.Hspec

main :: IO ()
main = hspec do
  describe "Counter" do
    it "completes at the limit" $ withEnv \env ->
      withWorker env (counterTypes deploy) do
        run env (C.execute counter "counter-1" (C.startWorkflowOptions "counters") 2 3) `shouldReturn` 3

    it "continues as new below it, sleeping a minute each run" $ withEnv \env ->
      withWorker env (counterTypes deploy) do
        h <- run env (C.start counter "counter-2" (C.startWorkflowOptions "counters") 0 3)
        -- The result and the history both follow the chain of runs.
        C.waitWorkflowResult h `shouldReturn` 3
        evs <- map (^. History.maybe'attributes) . toList . (^. History.vec'events) <$> C.fetchHistory h
        length [() | Just (HistoryEvent'WorkflowExecutionContinuedAsNewEventAttributes _) <- evs] `shouldBe` 2
        length [() | Just (HistoryEvent'TimerFiredEventAttributes _) <- evs] `shouldBe` 3

    it "continues as new to a linked successor run of the same workflow" $ withEnv \env ->
      withWorker env (counterTypes deploy) do
        h <- run env (C.start counter "counter-3" (C.startWorkflowOptions "counters") 2 4)
        C.waitWorkflowResult h `shouldReturn` 4
        -- A handle with no run ID reaches the current run.
        current <- run env (C.describeWorkflowExecution h {C.workflowHandleRunId = Nothing})
        let execution = C.workflowExecutionInfo current ^. Workflow.execution
            successor = execution ^. Common.runId
            RunId first = fromJust (C.workflowHandleRunId h)
        evs <- map (^. History.maybe'attributes) . toList . (^. History.vec'events) <$> C.fetchHistory h
        execution ^. Common.workflowId `shouldBe` "counter-3"
        successor `shouldNotBe` first
        -- The history follows the chain, so it holds each run's start and close.
        [a ^. History.continuedExecutionRunId | Just (HistoryEvent'WorkflowExecutionStartedEventAttributes a) <- evs]
          `shouldContain` [first]
        [a ^. History.newExecutionRunId | Just (HistoryEvent'WorkflowExecutionContinuedAsNewEventAttributes a) <- evs]
          `shouldContain` [successor]

deploy :: ConfigM () ()
deploy = setNamespace "default" >> setTaskQueue "counters"
