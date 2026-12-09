# Paths

A design leaves some choices to input: whether an `if` is taken, how many passes a loop runs,
which `await one` case wins, when an input no workflow sends arrives. `twf run` derives an
execution by taking a default for each ([the unaided defaults](#unaided-defaults)). A **path**
names the execution an author means instead: it answers those choices, and nothing else, under
the heads the design writes for them. A path is checked with its design, so a choice the design no
longer has is a diagnostic, never a silent drop.

## The file

Paths live in `.twfp` files, beside the `.twf` files of a package. A `.twfp` is a package file: it
begins with the same optional `package` clause and imports as a `.twf`
([14 — Packages and Imports](./14-packages-and-imports.md)), belongs to its directory's package,
and is walked wherever a `.twf` is ([15 — Modules](./15-modules.md#inputs)). Then come its paths,
any number per file.

- A path is a package-scoped symbol: `Name` inside its package, `pkg.Name` from outside, through
  an import. Two paths with one name in a package are `PATH_DUPLICATE`, at both.
- The natural home of a path is the package of the run's root workflow. A library ships paths for
  its own workflows in its own package.
- Its imports resolve as a `.twf`'s do, and an import only a path names is used.
- `compose Other` (or `compose pkg.Other`) takes another path's answers. The composing path's own
  answer to a choice overrides a composed one, whatever their scopes. A composed path's package
  must be in the run (`PATH_COMPOSE_EXTERNAL`), a package holding only `.twfp` files included; a
  path may not compose itself (`PATH_COMPOSE_CYCLE`).
- Only diagnostics reach the wire: `twf parse` and `twf graph` print nothing of a path, `twf check`
  reports its diagnostics, `twf run --path` takes it. An error in a `.twfp` fails only a run along
  a path from that file, its own or one it composes, transitively.

Two turns of an agent, the user's prompt between them: the first calls one tool, the second
answers at once. The sandbox's choices come from its own package's path.

```
package agent

import "github.com/jmbarzee/temporal-agent-sandbox/twf/sandbox/v1"

path TwoTurns
	compose sandbox.LeasedTwice
	workflow Agent
		if (resume == null)
		for @1: 2
			pass 2:
				if (reply.toolCalls == null)
		for @2:
			if (reply.toolCalls == null)
```

## Lanes

A path's lines are lanes:

- `workflow Name` or `workflow pkg.Name` answers the choices of every run of that workflow, named
  as a design names it: bare in the path's own package, qualified through an import otherwise,
  whatever namespace the workflow runs in. A lane is one of three cases:
  - its workflow is in the run: its lines are checked and answered;
  - its qualifier is an import whose package is not in the run: the lane is external, contributes
    nothing, and lines under it are reported once (`PATH_EXTERNAL_LANE`, a warning);
  - its qualifier is no import, or its package in the run defines no such workflow:
    `PATH_UNDEFINED_LANE`.
- `outside Name` declares a participant outside the design, lane `outside:Name`. Its events exist
  only as `occur` lines, each anchored to a statement of a checked lane (below).

## Selectors and answers

Under a lane, each line is a **head**: a statement's first line as
[06 — Statement Syntax](./06-statement-syntax.md) writes it, nested as the design nests it. A head
ending in `:` descends into what the statement holds. Heads compare as twf renders them: a head is
read by the statement parser and rendered as the [head text](#head-text), so `-> (x)` reads as
`-> x`; a head that parses as no statement (`else`, an assignment) compares as written, up to
whitespace. Siblings sharing a head are told apart by `@n`, their rank from 1.

| Line | Answers |
|---|---|
| `if (c)` | taken; with `else:` under it, not taken |
| `case v` or `else` under `switch (e):` | that branch |
| a case under `await one:` | that case wins; the others never resolve |
| `for …: n` | the loop runs n passes, 0 included |
| `pass n, m:` under a `for` | scopes the lines under it to those passes |
| `arrives Input at pass n` under a `for` | outside input `Input` arrives as pass n begins |
| `occur Lane "what"` under any head | an event of `outside Lane`, after the statement's anchor in the pass |
| `attempt n: reason` | reserved for a call's outcome; a syntax error until it is answered |

- Any other head only descends. A head the design does not have is `PATH_STALE_HEAD`, naming the
  deepest ancestor that still resolves; a bare head siblings share is `PATH_AMBIGUOUS_HEAD`. An
  answer its statement cannot take is `PATH_MISPLACED_ANSWER`.
- Of the answers to one choice whose passes hold, the path's own beat those it composes; among
  its own, the innermost scope wins, then the later line.
- An `occur`'s anchor is a call's `start`, after its dispatch (its end, when it has no dispatch
  edge); under any other statement, that statement's first event. An `occur` follows its anchor;
  nothing yet orders a workflow event after an outside one.
- A run the path answers for that it leaves open, waiting at a race or an arrival it never
  satisfies, is `PATH_RUN_INCOMPLETE`, a warning from `twf run --path`.
- An input a lane schedules with `arrives` arrives only where the path says; every other outside
  input keeps its default.

One training job, with AWS Batch as an outside lane: its host is reclaimed in the fourth chunk,
and the fifth waits on two capacity checks, the second finding the job failed.

```
package training

path OneJob
	outside Batch
	workflow Training
		if (batchJob == null):
			activity SubmitBatchJob(job, "training-{job.id}") -> batchJob:
				occur Batch "SubmitJob"
				occur Batch "launch instance"
		for (start < job.totalSteps): 6
			pass 3:
				promise chunk <- activity RunTrainingChunk(job, start):
					occur Batch "spot interruption notice"
			pass 5:
				for: 3
					pass 1:
						await one:
							timer(checkEvery)
					pass 2:
						await one:
							timer(checkEvery):
								if (status.terminal)
		activity TerminateBatchJob(batchJob):
			occur Batch "TerminateJob"
```

## Unaided defaults

Every choice a path does not answer takes its default, as `twf run --help` lists them: an `if` is
not taken, a `switch` takes its `else`, a loop runs one pass, the first listed ready `await one`
case wins, an input no workflow sends arrives when first awaited, a call succeeds on its first
attempt.

## Head text

The head text is a versioned public format: `stmtid`'s rendering of a statement's first line,
pinned by its goldens. Paths and every committed `execution.json` key on it, so a change to the
rendering is a breaking change, shipped as a `0.x` minor.

## Grammar

```
path_file ::= [package_clause] import_decl* path_def*
path_def  ::= 'path' IDENT NEWLINE INDENT path_line* DEDENT
path_line ::= 'compose' qualified_ref NEWLINE
            | 'outside' IDENT NEWLINE
            | 'workflow' qualified_ref NEWLINE [INDENT selector* DEDENT]
selector  ::= head NEWLINE                                    # selects
            | head ':' [NUMBER] NEWLINE [INDENT selector* DEDENT] # descends; NUMBER counts a for's passes
            | 'pass' NUMBER (',' NUMBER)* ':' NEWLINE INDENT selector* DEDENT
            | 'arrives' IDENT 'at' 'pass' NUMBER NEWLINE
            | 'occur' IDENT STRING NEWLINE
            | 'attempt' NUMBER ':' IDENT NEWLINE              # reserved
head      ::= the first line of a statement or await one case, without its ':' (06), ['@' NUMBER]
```

`path`, `compose`, `outside`, `pass`, `arrives`, `at`, `occur` and `attempt` are identifiers, not
keywords: a `.twfp` lexes with the design's lexer unchanged.
