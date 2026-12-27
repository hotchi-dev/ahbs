# AHBS: Agent Hackathon and Benchmark Sandbox

AHBS gives several coding agents the same task, limits and clock, then compares
what they built. It runs on [T3 Code](https://github.com/pingdotgg/t3code) and
spreads the sessions over as many computers as you have.

| Folder | What it is |
|---|---|
| [`RULES.md`](RULES.md) | the rules every session follows |
| [`tasks/`](tasks/README.md) | the tasks contestants receive |
| [`care/`](care/START_HERE.md) | where each contestant starts: the start page, advice, and the prompts of the five turns |
| [`starter/`](starter/README.md) | what a project begins with: a small program, a test and a Makefile for each language |
| [`skills/`](skills/README.md) | the guides contestants may use, and the one that makes the results PDF |
| [`round.json`](round.json) | this round: tasks, languages, models, limits |
| [`plan/`](plan/main.go) | turns the round and your nodes into a schedule |
| [`launch/`](launch/main.go) | runs the sessions and saves what they made |
| [`image/`](image/Containerfile), [`box/`](box/main.go) | the sandbox, and the program that looks after it from inside |
| [`lab/`](tasks/infra/LAB.md) | four Linux distributions as micro VMs inside a sandbox, with cables to cut and clocks to move |
| [`judge/`](judge/draft.md) | what the AI judges are told about drafts and entries |
| [`clock/`](clock/main.go) | tells each agent the time, its budget and its resource use on every turn |
| [`code/`](code/main.go) | the MCP server that lets every harness ask the language servers of Go, Rust, Python and TypeScript |
| [`usage/`](usage/usage.go) | counts tokens and prices them at API rates |
| [`nodes/`](nodes/k3s.yaml) | limits for nodes that are Kubernetes clusters |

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

| Field of a node | Meaning |
|---|---|
| `name` | what you call it |
| `ssh` | SSH alias, left out for the computer you run the tools on |
| `sandbox` | `vm`, `container` or `pod` |
| `engine` | `docker` (default), `podman`, or `colima` for VMs on a Mac |
| `kubectl`, `kube_node` | for pods: the command that reaches the cluster, and the node's name there |
| `at_once` | sessions at the same time |
| `keep_gib` | memory to leave for everything else |
| `gpu` | `amd`, `nvidia`, or `shared` when the graphics card uses the main memory |
| `gpu_total_gib` | graphics memory all sessions there may use together |
| `limits` | `cpus`, `memory_gib`, `disk_gib` and `gpu_gib` for every session there, whatever the task |
| `disk` | folder on an SSD for the sessions, default wherever the engine keeps its data |
| `sets` | `task/run` for all languages, or `task/run/language` |

| Other field | Meaning |
|---|---|
| `models.url` | a service with the Anthropic, OpenAI and Gemini APIs, such as [CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI) |
| `models.key_file` | file with its key, as plain text or JSON with `apiKey` |
| `deny_hosts` | web hosts sessions may not reach, subdomains included, and addresses such as `192.0.2.7` or `192.0.2.0/24`. A name does not cover other names of the same server, so add its address if nothing else shares it |
| `judges.models` | up to three AI judges, one from each maker: Claude, GPT and Gemini models. They judge one after the other and are the same for every session |
| `judges.checks` | your own checks, a folder with one folder for each task and a program `run` in it. See below |
| `templates` | private files from your own Git checkouts, which every session may read |

A set is one task, language and run, built by every model. It never spans two
nodes, so models are only compared under the same conditions. `plan` refuses a
config that leaves out a set or plans one twice. A node without sets is a spare.

- A VM keeps the memory it has touched, so `check` wants its full limit to be
  free. Containers give file cache back, so it wants 5 GiB for each.
- A computer can be in the list twice, with its own sandbox and sets each time,
  such as VMs for one task and containers with the graphics card for the other.
  `check` adds them up.
- Tasks with `gpu_gib` only go to nodes with a `gpu`. On AMD cards the kernel
  enforces the limit. What does not fit goes to the main memory. NVIDIA has no
  such limit, so one session gets the whole card. The sandbox gets the driver from
  the node, and needs nothing else installed there. A Mac needs `krunkit` from
  Homebrew. Its card serves programs that use Vulkan, and web pages are drawn in
  software.
- Tasks marked `kvm` start micro VMs inside the session. They need a VM with
  nested virtualization. Most rented servers cannot do that.

## Run a round

```sh
go build -o bin/launch ./launch
bin/launch image                      # build the sandbox and put it on every node
bin/launch check                      # test an empty sandbox on every node, no model used
bin/launch check -full                # the same with as many at once as a wave has
bin/launch trial -node NAME -yes      # a two-minute rehearsal with each model
bin/launch run -wave 1                # list what would run, then add -yes
bin/launch status
```

Keep `launch run` alive for the whole wave, for example with
`systemd-run --user --working-directory=$PWD bin/launch run -wave 1 -yes`. Do
not start it from an agent's thread: when T3 Code updates itself, it ends
everything that was started there. If it stops, start the same command again.
It picks up its sessions, and their requests wait up to three minutes for it.
That also goes for sessions that could not be saved: their sandboxes stay until
they are.

Each session has [five turns and a budget of 4 hours](RULES.md#time). The launcher
sends them. When the third ends, it saves the draft for the judges, says where it
is and waits up to 45 minutes for their notes. So a session can take longer than
its budget: about five hours if the lead uses all of it.

**Try a round out first.** `-pace 8` divides every time by 8: five turns and a
budget of 30 minutes, with the same sandboxes, judges and checks. The lead is told.
Give it a folder of its own with `-results results/mock`, first for `launch image`
and then for every other command, so that it is never mixed
with the real sessions.

With `judges` in the config the launcher has each draft judged itself, in the
sandbox of its waiting session. Your own notes go first if you hand in some.

While a wave runs:

| Command | What it does |
|---|---|
| `launch open ID` | shows a session's T3 Code in your browser. The contestant could change that page, so only look |
| `launch feedback ID FILE` | hands over the judges' notes on the draft, which start the fourth turn |
| `launch finish ID` | ends a session early and saves it |

### Judging what is finished

```sh
bin/launch judge -wave 1 -yes         # or -only ID,ID, and -draft for the drafts
```

Entries are judged in fresh sandboxes on the node that built them. Your checks come
first, for one entry at a time on a computer, because they measure too. So start this
when no wave is running. Then the AI judges look at as many entries at once as the
node has places, each judge at a new copy. What they say is saved in
`judged-entry-TIME/` next to the entry. If it stops, start the same command again: it
keeps what was checked and leaves out what was judged, unless you add `-again`. A
session's own pace shortens this too, unless `-pace` says otherwise.

Up to three models can judge, and each needs a harness: `claude-*`, `gpt-*` and
`gemini-*` have one. Take one from each maker, so that no lead is judged mostly by its
own family.

`launch scores` then writes the tables for the PDF to `results/`: `entries.csv`,
`scores.csv`, `cells.csv` and `usage/`. `ratings.csv` has every single score and
`measured.csv` everything the checks measured, such as memory for each size of world.

`run` from your checks is started in the project as a user of its own, with `draft`
or `entry`, the language and the seconds it has as arguments. It prints one line of JSON for each check:

```json
{"check": "a machine loses power", "ok": false, "saw": "3 of 40 sessions stopped"}
```

A line may have `measured`, an object of names and numbers. `app_mib`, the highest
memory of the finished app, and `app_s` go into the tables. So do `app_avg_mib` for its
average, and `app_own_mib` and `app_own_avg_mib` for both without file cache. Whatever the checks put into `/judge/home/keep` is saved with the
result, for example memory over time, so that it can be read another way later.

A folder `given` next to `run` is for the AI judges. They find it at
`/judge/home/given/`: for example a real world save to open.

The name of a check for extra credit begins with `extra: `. It is in the letter and in
the tables, but does not decide whether an entry is finished.

If `run` ends with anything but 0, or 124 and 137 for time that ran out, the launcher
takes the checks for broken and not the entry. Nothing is counted then, and the same
command tries again.

Leave `ok` out when a check could not be tried. For a draft it has 15 minutes, for
an entry an hour. The contestant reads these lines, so they must not say what the
check does beyond its name. Do not publish the checks.

**Who made it.** Judges get the files of an entry with a history of one commit, because
harnesses sign commits with their model. `launch` also names the files that mention a
model of the round. It changes nothing in them.

**What this cannot rule out.** An entry runs as the same user as its judges, because
they have to use it. It could read what they have there, call their models or change
their files. The rules forbid it, `launch` names every file of an entry that mentions
those places, and `judged/models.jsonl` has every request. Look at the winner's code
yourself before you trust its scores. The lead itself never gets there: it is frozen
or gone while judges work, its folders are closed to them, and what they leave
anywhere is removed before it goes on.

### What a sandbox is

- **One session each,** with T3 Code, the three harnesses and the tools for all
  languages. [`versions.json`](image/versions.json) pins what the makers of the
  models publish. Every node of an architecture runs the same image.
- **No key.** The launcher adds it to model requests on its own computer, and
  passes only the models that lead may use ([`round.json`](round.json)).
- **No network of its own.** Containers and VMs reach public HTTPS sites through
  the launcher, and nothing private. Pods use the cluster's network, so apply
  [`nodes/k3s.yaml`](nodes/k3s.yaml) first.
- **The same tools.** Every harness has the same MCP servers, a browser, library
  documentation and language servers, and no others ([`mcp.go`](internal/round/mcp.go)).
- **Its own clockwork.** `box` runs as root inside, out of the agent's reach. It
  records CPU and memory every second and keeps the session's time. Between two
  turns it freezes what the lead left running. When a debug turn or the budget is
  over, it ends the agent's processes, launcher or not.
- **Marked.** Everything the launcher makes on a node has its id, which is in
  `results/owner`, in its name and on it. It deletes only what has that mark.
- **Not root for the agent.** Packages come from each language's own manager.

A `vm` on Linux needs Docker and `/dev/kvm`, nothing else. Disk use is limited
to the 64 GB in VMs and pods. In a container it is only recorded.

### What is saved

In `results/sessions/ID/`:

| File | From | What it is |
|---|---|---|
| `run.json` | launcher | what ran where, how long the lead worked, and anything odd |
| `metered.json` | launcher | tokens and cost, counted from the models' answers. The share of helpers is the harness's |
| `models.jsonl`, `web.jsonl` | launcher | every request it passed on |
| `entry.tar.gz`, `draft.tar.gz` | sandbox | the project at the end and after the third turn |
| `resources.jsonl` | sandbox, root | CPU and memory every second |
| `calls.jsonl` | sandbox, root | when each call to the browser and the docs began and ended, as the hook reported it. The time that was free is in `state.json` |
| `state.json` | sandbox, root | what `box` did and when |
| `usage.json` | sandbox | the harness's own token count, split into lead and helpers |
| `logs.tar.gz`, `clock.tar.gz` | sandbox | the records of the harness, T3 Code and the clock |

The agent can write to what the last two rows and the project come from, so
treat them as untrusted. Missing or doubtful data is listed under `Notes` in
`run.json`. Without the entry, the trace and the state, a session does not count
as saved, and the launcher tries again. If something else is missing, it stops
the sandbox but keeps it.

Make the PDF with the [`ahbs`](skills/ahbs/SKILL.md) skill.

## The clock

> Time: 1:05 pm PST. Build, next turn in 1h25m. Budget: 1h05m used, 2h55m left.

Every turn starts with that line. Every five minutes, and when a turn
is due, the lead also sees tokens, cost, container and app use, and code size by
language. Hook text is read again on every later turn, so the long line is not
sent each time. To use the clock elsewhere, write `clock config HARNESS` to:

| Harness | File |
|---|---|
| `claude` | `/etc/claude-code/managed-settings.json` |
| `codex` | `/etc/codex/requirements.toml` |
| `antigravity` | `hooks.json` in `~/.gemini/config`, or in `userdata/providers/antigravity/SHA256/config` of the T3 Code folder, where SHA256 is that of the provider entry's name |

## Status

- **Tested with real models, start to finish:** sessions at an eighth of the time
  (`-pace 8`) for both tasks, on containers with an AMD and an NVIDIA card, on VMs under
  Linux and on Colima VMs on an Apple silicon Mac, with all four leads. Each went
  through the five turns, the draft, the hidden checks, two AI judges, their feedback
  and the saved entry, and then through the final judging in a fresh sandbox.
- **Tested by breaking it:** the launcher was killed while leads built and while judges
  worked, and went on each time. Tokens of a request that was open at that moment are
  missing from the count, and the session's notes say so.
- **Tested without a model:** `launch check` on every kind of node. In the VMs it
  starts the lab, cuts links, moves a clock, kills a machine and rents one.
- **The tables and the PDF** were tested with a made-up round of 72 sessions.
- **Not tested yet:** pods, and sessions of full length.
- The hidden checks are not here, or they would stop being hidden. Test yours against
  a solution that you know is right and against ones that you broke on purpose. In the
  first try-out several of ours were wrong and the contestants were right.

`go test ./...` tests the tools. `skills/ahbs/scripts/study.sh test` tests the
PDF. `tasks/route/java/test.sh` tests the Java bridge.
