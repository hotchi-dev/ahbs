# The real apps

Claude Code, Codex, Antigravity, Pi, OpenCode and T3 Code are installed in your
sandbox. `lab apps centos,ubuntu,arch` copies all but T3 Code to the machines.
They need glibc, so not to `alpine`.

There is no model in the lab. `agent model` stands in for one, on this computer
and on every machine:

```sh
agent model -listen 127.0.0.1:9000 &
```

It speaks the APIs of Anthropic, OpenAI and Gemini and does what the prompt says.
The prompt has the word SCRIPT and a [script](STANDIN.md#scripts), whose subagents
become real subagents of the app:

```sh
P='SCRIPT {"steps": [{"write": "plan.md", "text": "First the form."}, {"think": 30}, {"run": "make >> log"}, {"say": "Done."}]}'
```

The model remembers nothing. It counts the results in the conversation that the
app sends and goes on with the next step. So an app that resumes with its whole
history finishes the script, and one that lost a part does that part again.

| App | How to point it at the model |
|---|---|
| Claude Code | `ANTHROPIC_BASE_URL=http://127.0.0.1:9000 ANTHROPIC_AUTH_TOKEN=none claude -p --dangerously-skip-permissions --model scripted "$P"` |
| Codex | in `config.toml`: `model = "scripted"`, `model_provider = "s"`, and `[model_providers.s]` with `name = "s"`, `base_url = "http://127.0.0.1:9000/v1"`, `wire_api = "responses"` and `experimental_bearer_token = "none"`. Then `codex exec --dangerously-bypass-approvals-and-sandbox "$P"` |
| Pi | in `~/.pi/agent/models.json`: `{"providers": {"s": {"baseUrl": "http://127.0.0.1:9000/v1", "api": "openai-completions", "apiKey": "none", "models": [{"id": "scripted"}]}}}`. Then `pi --provider s --model scripted -p "$P"`. It has no subagents of its own |
| OpenCode | in `~/.config/opencode/opencode.json`: `"permission": "allow"`, `"model": "s/scripted"` and `"provider": {"s": {"npm": "@ai-sdk/openai-compatible", "options": {"baseURL": "http://127.0.0.1:9000/v1", "apiKey": "none"}, "models": {"scripted": {"tool_call": true}}}}`. Then `opencode run "$P"` |

Start commands from scripts with `</dev/null`, or an app may read the rest of the
script as its prompt.

T3 Code and Antigravity want a sign-in for this. For them the checks compare
files: what is in the app's folders on the other machine, and whether its
databases open and hold the same sessions. The apps' own documentation and source
say more about their formats.

You are running inside one of these apps yourself. Use another home folder for
your experiments, such as `HOME=/tmp/try`, and leave `~/.t3` and your own
harness's folder alone.
