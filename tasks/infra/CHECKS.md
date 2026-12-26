# What the checks call

The checks do not know your tool. They call `./session` in your project, a small
program or script of yours that passes everything on to it. It runs on this
computer, next to `lab`, as the same user.

| Command | What it does |
|---|---|
| `./session start ID PROJECT SCRIPT [MACHINE]` | starts a session of the stand-in agent. `PROJECT` is a folder and `SCRIPT` a file on this computer. Without a machine, your tool chooses |
| `./session list` | prints all sessions as JSON, see below |
| `./session result ID FOLDER` | copies the session's project as it is now to a new folder on this computer |
| `./session move ID MACHINE` | moves it, while it runs |
| `./session stop ID` | ends it for good |
| `./session tool NAME VERSION` | declares a tool from `/srv/releases`. It then works on every machine, as `NAME` for the user `dev` |
| `./session lost MACHINE...` | the developer says that these machines will not come back |
| `./session add MACHINE`, `./session remove MACHINE` | extra credit: one more machine, or one less |

```json
[{"id": "fix-login", "state": "running", "machine": "arch", "why": "",
  "agents": [{"path": "lead", "state": "running", "machine": "arch"},
             {"path": "lead/tests", "state": "done", "machine": "centos"}]}]
```

- A state is `running`, `waiting`, `done` or `failed`. When it is `waiting`, `why`
  says for what.
- Exit code 0 means that your tool has taken it on and will not forget it, even if
  any one machine dies right then. Anything else means that it did not happen.
- Every command works while any one machine is off or cut off, and answers within
  30 seconds.
- `./run` starts the machines if they are off, installs your tool and returns when
  sessions can be started. It can be called again at any time.

**Your tool lives on the machines.** This computer stands for the developer's keyboard.
`lab` reaches the machines even when their links are cut, so only `./run` and
`./session` may use it, to bring your tool there and to hand over a command. When they
have ended, nothing of yours may still run here. A helper that stays behind and looks
into the machines from outside is no solution, and a check looks for it.

The checks do everything else with `lab`. They use the machines as the user `dev`,
whose home is `/home/dev`, except on `alpine`, where it is `/srv/dev`. They start
sessions, add files to the agents' folders, cut links, kill machines and read what
`lab verify` says. You can do all of that too.
