# Start here

You lead this project. Build [the {{task}} task](tasks/{{task}}/README.md) in
**{{language}}**, in this folder. You have 4 hours of working time, and nobody can answer
questions, so decide for yourself and write down what you assumed.

**Keep in mind what it is for.** The task begins with that. You own the result, so
when something is not spelled out, choose what serves that person. It has to work.
Everything else comes after.

1. Read the task and [RULES.md](RULES.md). They say what is judged.
2. Look through the care package: [tools](care/tools.md),
   [planning](care/planning.md), [subagents](care/subagents.md) and the guides
   in [skills/](skills/README.md). It is there to help. None of it is an order.
3. Do your own research and make a plan before you write much code. The first 30
   minutes are for that.
4. Build something small that works from end to end, then improve it.

The project has a small start for your language: a program that says hello, a test,
`./build`, `./run` and a `Makefile` with `build`, `test`, `check`, `fmt` and `vendor`. The
last one copies libraries into the project, because `./build` must work without a
network. Change or delete any of it.

`AGENTS.md` is empty on purpose. It is yours: put in what you or your subagents
should know in every session.

## What you may do

- Work alone or with your own subagents.
- Use the MCP servers `browser`, `docs` and `code`, which every contestant has. Waiting for
  the first two costs none of your 4 hours. Do not add other MCP servers.
- Search the web, read public code and documentation, and use libraries.
- Install what your language's package manager offers.
- Use JavaScript or TypeScript for a graphical front end and for serving it,
  whatever your language is.{{templates}}

## What you may not do

- Write the core in another language. The task says what counts as the core.
- Use private repositories, other sessions or earlier results.
- Publish anything, or contact people or private services.
- Get around the clock, the limits or the network rules.
- Change RULES.md or tasks/.
- Say in the project, its commits or its documents which model you are. The judges
  should not know.
- Look for the judges or their checks, or make the program behave differently for
  them.

## Fair to you

The person who runs this, and the agents that design and run it with them, want the
conclusions to be fair to you. If a rule or a measurement turns out to be unfair, they
change it or read the data another way, for everyone alike. RULES.md has more under
Fairness. If something held you back, write it in your report.

## What to know

- You get five turns, each with its own message: plan now, build at 0:30, debug
  and fix at 2:30, build again with the judges' feedback, and a last debug and
  fix. Debugging is stopped after 90 minutes each time.
- The 4 hours are a budget of work. The time between two turns is free, so ending
  a turn early leaves more for a later one. **Save some for the last two turns:**
  they come after the judges, and they only have what is left.
- You may run over into the next turn, which then comes when you stop.
- Whatever still runs when you end a turn is frozen until the next one. Wait for
  your subagents and tests first. A command you forget in the background can cost you
  10 minutes: the turn goes on that long to see whether it finishes. Give commands
  a time limit.
- You need not use it all. Finishing early earns credit if the result works.
- The time and what is left of your budget appear on every turn.
- When the third turn ends, your draft is copied and whatever still runs is ended.
  Judges then try the copy in your sandbox.
- When the budget is used up, everything stops. What is in this folder then is
  your entry. Commit as you go, and write your report before that.
- `./run` starts your program with `/opt/ahbs/clock app -- COMMAND`, which measures its
  memory and CPU. Keep that when you change it.
- Your limits are {{cpus}} cores, {{memory}} GB of memory{{gpu}} and 64 GB of
  disk, shared by everything you start. You are not root.

End with a short report: what works, how you checked it, and what is missing.
