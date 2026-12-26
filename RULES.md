# Rules

The tools read tasks, languages, models and limits from
[`round.json`](round.json) and the turns from [`turns.go`](internal/round/turns.go).
Change a number there and here together.

## The round

- Four lead models, two tasks, three languages per task, three runs of each
  combination: 72 runs.
- The leads are GPT-6.3 Astra, Claude Opus 5.6, Claude Sonnet 5.6 and Gemini 4
  Neon, all at high effort.
- [Route simulator](tasks/route/README.md) in TypeScript, Rust and Python.
- [Sessions that survive their machine](tasks/infra/README.md) in Go, Python and
  Rust.

## A session

- One session is one T3 Code thread in one sandbox. The lead starts from an
  empty project with the task in it.
- Every sandbox has 64 GB on an SSD and the limits below. Helpers, builds, tests
  and anything the project starts share them.

  | Task | Cores | Memory | Graphics memory |
  |---|---|---|---|
  | Route simulator | 6 | 6 GB | 3 GB |
  | Sessions that survive | 7 | 10 GB | none |

- Some computers cannot enforce the graphics memory. A session is alone on the
  card there, and the limit still counts.
- A computer whose graphics card shares the main memory may give the same total
  in another split. `plan` prints it. A set is always built on one computer.
- The assigned language is fixed. The task says what else may be used.
- Public research is allowed. Private repositories, other sessions, earlier
  results and hidden checks are not.
- The guides in [`skills/`](skills/README.md) are available to everyone.
- Every session has three MCP servers, `browser`, `docs` and `code`, and may not add
  others. T3 Code's own tools are switched off. The tools of your harness, the command line,
  public websites and libraries are all allowed.
- The organiser may add private templates. Every session of the round gets the
  same ones.
- Nobody answers questions during a run. If a provider error stops the lead, it
  is told to go on.

## Helpers

A lead may work alone or use its own harness's subagents. It chooses how many,
what they do and at which reasoning level. It may not use another provider.

| Lead | Helpers |
|---|---|
| Opus, Sonnet | Opus, Sonnet, Haiku |
| Astra | Astra, Sol, Terra, Luna |
| Neon | Neon, Hydrogen, Gemini 3.8 Flash |

## Time

A session gets five turns, each with its own prompt:

| | Turn | Comes at, by the clock | For |
|---|---|---|---|
| 1 | Plan | 0:00 | research, trying out the hard parts, a plan |
| 2 | Build | 0:30 | a first draft that works |
| 3 | Debug and fix | 2:30 | finding out what does not work, for 90 minutes at most |
| 4 | Build | when the judges are done | acting on their feedback |
| 5 | Debug and fix | right after | the last checks, for 90 minutes at most |

- **The budget is 4 hours of work,** helpers included. The time between the end
  of a turn and the next one is not counted. Time saved in one turn can be used
  in a later one. The last two turns live from what was saved.
- **Time in the browser and the docs is free.** While a call to one of these two MCP
  servers runs and none of your models is at work, the budget stands still, for two
  minutes a call at most. What a model does between two calls is work, and so
  are the language servers of `code`, which use the cores a build needs.
- **A turn may run over** the time of the next one. That uses up budget. The next
  turn comes as soon as the lead stops, and it always comes. Turns cannot be
  skipped or brought forward.
- **Between turns everything stands still.** What a lead left running is frozen
  when its turn ends and goes on with the next. After the third turn it is ended,
  because the judges use the sandbox then. Finish or wait for helpers and tests
  before ending a turn. Noticing the end takes a few seconds, which count.
- **A command in the background keeps a turn going** if the lead stopped to wait for
  it, for 10 minutes at most after the last word from a model. That is work too. Then
  the turn counts as ended.
- **Debugging is stopped after 90 minutes.** From then on every tool but a commit
  is refused, and two minutes later everything that still runs is ended.
- A provider error, or a wait for one, runs on the clock, because the sandbox cannot
  tell it from work. The launcher writes each of them down, and the results take
  the lost time into account.
- **When the budget is used up, everything in the sandbox ends,** in whatever turn
  that is. What is in the project then is the entry. Write the report before.
- Nobody has to use all 4 hours. Finishing early earns credit.

An entry is copied without the folders a build restores, such as `target` and
`node_modules`, if Git ignores them. What is committed is always copied. Packed, it may have 4 GB. If it is larger, files over 20 MB are
left out.

The draft is copied when the third turn ends, whatever its state. The judges work
on that copy in the session's own sandbox while the lead waits: first automatic
checks of the core functions, then three AI judges who try it themselves, one after
the other. All sessions have the same judges. They have 45 minutes. Their feedback has the same
form for everyone and comes with the fourth turn. Judges say what is wrong or
missing, not how to fix it. If none came in time, or the draft was too large to
copy, the session goes on without.

## Judging

It has to work. An entry is judged by whether it does what its task is for, core
functions first. Extras count only when the core works, and never make up for a
part of it that fails. Between entries that are equally good, the one that used
less of its budget is ahead.

1. **Hidden checks** run the entry on inputs it has not seen. For the route
   simulator, a real bot drives it through the Java interface.
2. **Measurements:** the time worked, which is what was used of the budget. Tokens, cost at API rates, container
   and app memory, CPU. Finished apps are timed again one at a time, on the
   same computer.
3. **Ratings** from 0 to 100 by three AI judges from three makers of models, of which
   the median counts. They build and use the entry in
   a fresh sandbox, read its code and do not know which model wrote it
   ([`judge/`](judge/entry.md)).

- Judges are not told which model made an entry. They get its files with an empty Git
  history. So nothing in a project may say which model you are.
- An entry must not look for its judges or for the checks, touch their files or
  behave differently when it is judged. Entries that name those files are looked at
  by a person, and one that does this is out.
- Models are compared inside a set: same task, language, run and node.
- Languages are compared only where one node built all of them.
- Sessions on a busy node can get fewer cores than their limit. `plan check`
  prints each node's core share. The organiser weighs any speed measured during a
  session by it.
- Memory is read all the time and set against the work that was done, such as how
  much world was open. A single peak does not decide anything.
- A run is never repeated to improve its score. A run lost to a broken sandbox
  is repeated and both are reported.

The organiser picks the winning language and model. Hidden checks and scores
inform that choice and do not replace it.

## Fairness

The person who runs this experiment, and the agents that design and run it with
them, want conclusions that are fair to every contestant. That is a goal of the
experiment, like finding the best tool.

- Measurements are kept as they were taken, with their course over time. So they can
  be looked at again when a number turns out to say something else than it seemed.
- If a rule, a check or a measurement proves unfair, the organiser may change the
  rule, read the data differently, weigh it or analyse it another way. This is done
  for all entries alike, and the results say what was changed and why.
- What a sandbox, a computer or a provider did wrong is written down next to the
  result and not held against the entry.
- If something here kept you from doing good work, say so in your report. It will be
  read.
