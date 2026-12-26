# Rules

The tools read tasks, languages, models and limits from
[`round.json`](round.json) and the phases from [`clock/main.go`](clock/main.go).
Change a number there and here together.

## The round

- Four lead models, two tasks, three languages per task, three runs of each
  combination: 72 runs.
- The leads are GPT-6.3 Astra, Claude Opus 5.6, Claude Sonnet 5.6 and Gemini 4
  Neon, all at high effort.
- [Route simulator](tasks/route/README.md) in TypeScript, Rust and Python.
- [Environment sync](tasks/infra/README.md) in Go, Python and Rust.

## A session

- One session is one T3 Code thread in one sandbox. The lead starts from an
  empty project with the task in it.
- Every sandbox has 8 cores, 8 GB of memory and 64 GB on an SSD. Helpers,
  builds, tests and anything the project starts share that.
- The assigned language is fixed. The task says what else may be used.
- Public research is allowed. Private repositories, other sessions, earlier
  results and hidden checks are not.
- The guides in [`skills/`](skills/README.md) are available to everyone.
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
| Neon | Neon, Hydrogen |

## Time

| Phase | Length |
|---|---|
| Planning | 30 min |
| Implementation | 90 min |
| First-draft testing, with feedback from the judges | 30 min |
| Fixes | 90 min |

The limit is 4 hours, helpers included. The lead budgets it. The clock keeps
running during provider limits and mistakes. At 4 hours everything in the
sandbox ends, and what is in the project then is the entry. Write the report
before. Finishing early is fine.

An entry is copied without folders that a build restores, such as `target` and
`node_modules`. Packed, it may have 4 GB. If it is larger, files over 20 MB are
left out.

The draft is copied at 2:00. Judges read that copy, and every session gets
feedback in the same form by 2:30. Judges say what is wrong or missing, not how
to fix it. Later notes are not passed on. A lead that stops before 2:00 gets its
feedback all the same. A run ends when the lead stops after its feedback. If
none came by 2:30, it ends the next time the lead stops.

## Judging

1. **Hidden checks** run the entry on inputs it has not seen.
2. **Measurements:** time from the prompt to the last answer of a model, or to
   the limit if the lead was still at work. Tokens, cost at API rates, container
   and app memory, CPU. Finished apps are timed again one at a time, with all 8
   cores, on the same computer.
3. **Ratings** from 0 to 100 by several AI judges. They read the code and logs
   and do not know which model wrote them.

- Models are compared inside a set: same task, language, run and node.
- Languages are compared only where one node built all of them.
- Sessions on a busy node can get fewer cores than their limit. `plan check`
  prints each node's core share. Judges receive it and weigh any speed measured
  during a session by it.
- A run is never repeated to improve its score. A run lost to a broken sandbox
  is repeated and both are reported.

The organiser picks the winning language and model. Hidden checks and scores
inform that choice and do not replace it.
