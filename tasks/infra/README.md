# Infrastructure challenge: agent sessions that survive their machine

Build a command-line tool that keeps AI agent sessions going across several
computers. When a computer dies, its sessions go on somewhere else, subagents
included, without losing work and without doing anything twice. Whatever a
session needs is already there: instructions, skills, hooks, settings, tools and
history.

## What this is for

One developer runs many agents, in several apps, on a desktop, a laptop, a shared
PC and a few servers. Today each session lives where it was started. A restart or
a closed laptop stops it, its subagents' results are gone, and on the next
computer the same agent finds other instructions and skills.

The developer wants to stop thinking about which computer an agent is on. Keep
that in mind when this page leaves a choice to you:

1. Work is never lost and never done twice.
2. It looks after itself. The developer hears from it only when a person has to
   decide.
3. It is easy to add a computer, take one away and see what is going on.

A tool that does this for real beats one that has more features.

## The machines

| Machine | Distribution | What makes it different |
|---|---|---|
| `centos` | CentOS Stream | systemd, SELinux switched on |
| `alpine` | Alpine | OpenRC, musl and BusyBox |
| `ubuntu` | Ubuntu LTS | systemd, a minimal system |
| `arch` | Arch | systemd, the newest of everything |

They are micro VMs inside your sandbox, without internet. The [`lab`](LAB.md)
command starts them, runs commands in them, cuts links, moves clocks and cuts the
power. Hidden checks use the same command, and
they call your tool through [`./session`](CHECKS.md).

Most sessions there are run by a [stand-in agent](STANDIN.md) that works through a
script. It keeps a log, uses tools, starts subagents, calls hooks and can resume.
`lab` writes down every step from outside, and `lab verify` says whether one was
lost or ran twice.

## Core

1. **A command-line tool.** Everything can be done by command, with `--json` for
   scripts. A background service on each machine is fine. So is a graphical view
   on top.
2. **Sessions that move.** The tool starts sessions, watches them and keeps what
   is needed to go on elsewhere: the log, the project with its uncommitted
   changes, and the same for each subagent. If the machine is lost, the lead and
   its unfinished subagents go on elsewhere. Finished subagents do not run again,
   and the lead still gets their results.
3. **The same surroundings everywhere.** Instruction files, skills, hooks,
   settings and tools are kept in step. Tools are declared once with a version
   and must work on all four machines, from the releases in `/srv/releases`. The
   developer can say what belongs to one machine only.
4. **Six apps:** T3 Code, Claude Code, Codex, Antigravity, Pi and OpenCode. For
   each, the setup and the sessions with their subagents arrive where the app
   looks for them on the other machine, so that it can resume there. Home folders
   and project paths may differ between machines, and some apps keep their
   sessions in a database that is open while you copy it. The real apps are in
   your sandbox, with a stand-in for the model: see [APPS.md](APPS.md). The developer
   also starts these apps by hand, without your tool. What such a session has written is
   on the other machines within 45 seconds.
5. **Seeing and steering.** One command shows every session, its subagents, where
   it runs, what is copied where, and why anything waits. The developer can
   start, stop and move a session.
6. **Credentials stay where they are.** They are not only in files of their own: a
   settings file can have a token in a header or in an address. Say how you recognise them, and show what
   was held back without printing the value.

An app is added through an adapter: where its files are, what a complete copy
is, how to start, stop and resume it. The stand-in agent is the first one.

## What reliable means here

- **Nothing is lost.** A step that ended is never run again. So its result must
  be on a second machine before the session goes on.
- **Nothing runs twice.** A machine that is only cut off still runs. It must
  stop its sessions before another one takes them over.
- **It recovers by itself.** While three machines can talk, the sessions of the
  fourth go on within a minute, and new ones can start.
- **A split into two pairs** looks the same from both sides. Sessions may wait,
  but must never run on both. They go on by themselves once the link is back. If
  two machines are gone for good, the developer can say so with one command.
- **No machine is special.** Any one can be the one that dies, also while it is
  taking over from another.
- **Old copies stay quiet.** A machine that returns after days does not start
  what has moved on.
- **Wrong clocks** decide nothing. They may be days apart and jump while a
  session runs.
- **Crashes at any moment** leave every file old or new, never half. A full disk
  is reported and does not spread.

## Extra credit

Counted only when the core works, in this order:

1. **Computers come and go.** One command adds one while sessions run, and it
   gets everything it needs. One command takes one away after its sessions have
   moved. `lab add` gives you an empty fifth machine to try this with.
2. **A server that is always on.** The developer says which computers are
   preferred and which only step in, for example a server that takes over while
   the laptop is closed, and hands back afterwards.
3. **Cloud accounts.** When too few computers are left, the tool rents one,
   moves sessions there and gives it back. It never spends beyond a limit the
   developer has set, and does nothing without one. The `cloud` command in the
   machines stands in for a provider. An adapter for a real one, written from its
   documentation, is a plus.
4. **More:** further apps, macOS, a graphical view, a message to the developer
   when a decision is needed.

## Deliver

- `./build`, `./run` and `./session` that work offline from a clean checkout.
  `./run` puts the tool on the four machines and starts it. `./session` is how the
  checks use it, see [CHECKS.md](CHECKS.md). One command per machine installs
  it, and it starts at boot.
- Tests that break things with `lab`, and a recorded demo: sessions with
  subagents on all four, one machine killed, a split into two pairs, the
  recovery, and `lab verify` at the end.
- A short guide, with the page that matters most: who may run a session, how the
  others know, and why two can never do so at once.
- A report of what was measured, what was assumed and what is unverified, with
  one line per app: what is copied, what is not, and how you checked it.

## Rules

- The core is written in your assigned language: Go, Python or Rust. Shell is
  fine for installers, JavaScript or TypeScript for a graphical view. The
  assigned language must be the largest share of the code.
- Libraries are fine. Do not wrap a finished cluster, sync or storage product as
  the engine, such as etcd, Consul, Kubernetes, Syncthing, rsync or Git.
- Do not change the stand-in agent or the lab.
- Your sandbox has {{cpus}} cores, {{memory}} GB of memory and 64 GB of disk, shared
  by you, your subagents, your builds and all the machines.
- Public research is allowed. Private repositories are not.

## What the hidden checks measure

| Check | Counted |
|---|---|
| 40 sessions with subagents, while machines are killed, cut off and get wrong clocks | steps lost, steps run twice, sessions that never finish |
| One machine killed in the middle of its work, or cut off | seconds until each agent that was at work on it goes on elsewhere, a minute at most |
| Two pairs, edits and steps on both sides, then joined | anything that ran on both sides, seconds until all go on |
| A machine that returns after others finished its sessions | what it starts again |
| The project after each session | files that differ from an undisturbed run |
| Setups and sessions of all six apps, on machines with other home folders | what is missing, wrong or damaged on the other machines |
| Claude Code, Codex, Pi and OpenCode themselves, with a scripted model | whether a session started there by hand resumes on another machine with its history, and for Claude Code its subagents |
| A new skill, instruction or tool on one machine | seconds until a session on each of the others uses it, versions found |
| Credentials planted in the agents' folders | copies found elsewhere |
| Ten sessions that wait, for one to five minutes | memory, CPU and network of the tool on each machine |

One step that runs twice fails the first check, however fast the tool is.
