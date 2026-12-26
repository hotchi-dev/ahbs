# AHBS: Agent Hackathon and Benchmark Sandbox

AHBS gives several coding agents the same task, limits and clock, then compares
what they built. It runs on [T3 Code](https://github.com/pingdotgg/t3code) and
spreads the sessions over as many computers as you have.

| Folder | What it is |
|---|---|
| [`RULES.md`](RULES.md) | the rules every session follows |
| [`tasks/`](tasks/README.md) | the tasks contestants receive |
| [`skills/`](skills/README.md) | the guides contestants may use, and the one that makes the results PDF |
| [`round.json`](round.json) | this round: tasks, languages, models, limits |
| [`plan/`](plan/main.go) | turns the round and your nodes into a schedule |
| [`clock/`](clock/main.go) | tells each agent the time, its budget and its resource use on every turn |
| [`usage/`](usage/usage.go) | counts tokens and prices them at API rates |
| [`nodes/`](nodes/k3s.yaml) | limits for nodes that are Kubernetes clusters |
| [`t3/`](t3/codex) | what T3 Code needs in a sandbox |

The code, tasks and rules are under the [MIT license](LICENSE), except
`skills/property-based-testing`, which is CC BY-SA 4.0. Credits are in
[THIRD_PARTY.md](THIRD_PARTY.md).

## Set up your nodes

```sh
cp config.example.json config.local.json    # ignored by Git
go run ./plan check                         # reads free cores, memory and disk
mkdir -p results && go run ./plan > results/schedule.csv
```

Everything about your own computers goes into `config.local.json`. Git ignores
every `*.local.json` and `*.local.yaml` file, `.env` and `results/`.

| Field | Meaning |
|---|---|
| `name` | the node, and its environment name in T3 Code |
| `ssh` | SSH alias, left out for the computer you run `plan` on |
| `sandbox` | `vm`, `container` or `pod` |
| `at_once` | sessions at the same time |
| `keep_gib` | memory to leave for everything else |
| `disk` | folder on an SSD for the sessions, default the home folder |
| `sets` | `task/run` for all languages, or `task/run/language` |

A set is one task, language and run, built by every model. It never spans two
nodes, so models are only compared under the same conditions. `plan` refuses a
config that leaves out a set or plans one twice. A node without sets is a spare.

- A VM keeps the memory it has touched, so `check` wants its full limit to be
  free. Containers give file cache back, so it wants 5 GiB for each.
- Tasks marked `kvm` start micro VMs inside the session. They need a VM with
  nested virtualization. Most rented servers cannot do that.

## Prepare a sandbox

Each session is its own sandbox with T3 Code, the three harnesses, Git and one
provider's sign-in. Never mount your home folder into it.

1. Build the clock: `CGO_ENABLED=0 go build -o /opt/ahbs/clock ./clock`.
2. Add its hook for each harness:

   | T3 provider | Hook file | Also |
   |---|---|---|
   | `claudeAgent` | merge `clock config claude` into `~/.claude/settings.json` | |
   | `codex` | `clock config codex` in `~/.codex/hooks.json` | set [`t3/codex`](t3/codex) as the Codex binary path |
   | `antigravity` | `clock config antigravity` in `~/.gemini/config/hooks.json` | |

3. Put the task in a Git repository and commit it. Its `./run` starts the
   program with `clock app -- COMMAND`, which measures memory and CPU.
4. In a VM, run T3 Code in a systemd slice with the limits set, and point
   `AHBS_CGROUP` at that slice.
5. Run `clock start -project DIR` as the prompt is sent. It cannot be reset.
6. Check in a trial that the agent sees the line below.

> Time: 1:05 pm PST. Implementation: 55m left. Run: 1h05m used, 2h55m left.

Every five minutes, and when a phase changes, the lead also sees tokens, cost,
container and app use, and code size by language. Hook text is read again on
every later turn, so the long line is not sent each time.

Afterwards save `clock usage` before the sandbox goes, stop the sandbox at the
time limit from outside, and make the PDF with the [`ahbs`](skills/ahbs/SKILL.md)
skill.

## Status

- Tested: the schedule, the token counts, the PDF, the Java bridge, and the
  clock in Claude Code and Codex from the command line.
- Not tested yet: the clock inside T3 Code, and in Antigravity at all.
- Not built yet: sandbox images, a launcher, and `lab`, the command that runs
  the four distributions of the infrastructure task.
- The scripts that run judges and hidden checks are not here. The PDF skill
  says which tables it needs from them.
- Hidden checks are not published. They would stop being hidden.

`go test ./...` tests the tools. `skills/ahbs/scripts/study.sh test` tests the
PDF. `tasks/route/java/test.sh` tests the Java bridge.
