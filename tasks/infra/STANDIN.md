# The stand-in agent

For the real apps see [APPS.md](APPS.md).

`agent` is on all four machines. It behaves like a coding agent, without a model:
it works through a script.

```sh
agent start -id fix-login -dir ~/shop script.json
agent resume -id fix-login -dir ~/shop
agent show -id fix-login
```

| Exit code | Meaning |
|---|---|
| 0 | the session is done |
| 75 | paused, by a hook or SIGTERM. It can be resumed |
| 1 | something is wrong |

## Scripts

```json
{"steps": [
  {"write": "plan.md", "text": "First the form."},
  {"spawn": {"name": "tests", "steps": [{"run": "make test"}, {"say": "12 passed"}]}},
  {"think": 20},
  {"run": "git tag -a v2 -m v2", "check": "git rev-parse v2"},
  {"wait": ["tests"]},
  {"say": "Done."}
]}
```

| Step | What it does |
|---|---|
| `think` | takes that many seconds, as a model would |
| `run` | runs a shell command in the project |
| `write` | writes `text` to a file in the project |
| `spawn` | starts a subagent, which works alongside and can have its own |
| `wait` | waits for subagents and takes their answers |
| `say` | gives an answer. The last one is the result |

A step that had begun when the agent died is run again, unless its `check`
succeeds. A step that ended is not run again if the log says so.

## Files

Everything is in `~/.agent`, or in `$AGENT_HOME`:

| Path | What |
|---|---|
| `config.json` | hooks and settings |
| `AGENTS.md`, `skills/NAME/SKILL.md` | the developer's instructions and skills, as in the six apps. Keep them in step too |
| `sessions/ID/script.json`, `log.jsonl` | the lead |
| `sessions/ID/sub/NAME/…` | a subagent, with the same files |

Each line of a log is a `start`, `begin`, `end` or `done`, written and synced
before the agent goes on. Half a line at the end never happened. To resume a
session, the agent needs its folder and the project, and nothing else.

## Hooks

```json
{"hooks": {"before": "mysvc allow", "after": "mysvc save"}, "spawn": ""}
```

- `before` runs before every step, `after` after every step and at the end. Both
  get JSON on stdin: `when`, `session`, `path` (`lead` or `lead/tests`), `step`,
  `kind`, `folder`, `project`. The agent waits for them.
- If a hook fails, the agent pauses before it does anything else.
- A resumed agent calls `after` once more for the last step that ended, because it
  cannot know whether that was saved.
- `spawn` is for services that want to place subagents themselves. The agent
  calls it with the same JSON instead of starting the subagent, and `path` with
  `-path` starts it elsewhere: `agent resume -id ID -path lead/tests`. The lead
  waits until the subagent's log in its own folder says `done`.
- A subagent is a process of its own. It ends when its lead does.

## The ledger

In the lab, the agent also tells what it does to the outside. A step counts as
ended there once the `after` hook has succeeded, so a result that nobody could
save yet is not counted as lost. `lab verify` reads this:

- A step that ended and begins again was lost.
- An agent whose old process is still there when a new one starts runs twice,
  even if the old one says nothing. A process is there until it has ended.
