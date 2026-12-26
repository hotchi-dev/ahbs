# Infrastructure challenge: keep four machines in step

Build a service that keeps an agent and development environment the same on
four Linux machines, each running a different distribution. Any of them may be
off, cut off or crash at any moment. No change may be lost.

## Who it is for

A developer who works with coding agents on several machines. They add a skill
on one, fix a hook on another, install a tool on a third and leave a project
half-edited on the fourth. They want to sit down at any machine and find the
same environment, and to understand at once why something is not in sync.

## The four machines

| Machine | Distribution | What makes it different |
|---|---|---|
| `centos` | CentOS Stream | dnf, systemd, SELinux |
| `alpine` | Alpine | apk, OpenRC, musl and BusyBox |
| `ubuntu` | Ubuntu LTS | apt, systemd |
| `arch` | Arch | pacman, systemd, rolling versions |

They are micro VMs inside your sandbox. The supplied `lab` command starts and
stops them, runs commands in them, cuts and restores network links between any
of them, moves their clocks and kills them without warning. Each has a mirror
of a small package set. Hidden checks use the same command.

## What to keep in sync

1. **Agent setup:** instruction files, skills, hooks and settings for Claude
   Code, Codex and Antigravity. The sandbox has example data for all three.
2. **Development environment:** a declared list of tools with versions, shell
   setup and ordinary environment variables. The same declaration must work on
   all four, although package names, init systems and C libraries differ.
3. **Working files:** chosen project folders, including uncommitted changes,
   deletions, renames, symlinks and file modes.

Some settings belong to one machine only. Let the developer say which.
Credentials must not leave a machine. Say how you recognise them and show what
was held back, without printing the value.

## What reliable means here

- **No leader.** Any two connected machines sync with each other. There is no
  machine whose loss stops the others.
- **No lost work.** If two machines change the same thing while apart, both
  versions survive and the developer can see and settle the conflict.
- **Deletes stay deleted** when a machine returns after a long absence.
- **Crash safe.** After a kill or power cut in the middle of a write, every
  file is either the old or the new version, and the service resumes itself.
- **Wrong clocks** do not decide which change wins.
- **Full disk, half-written file, changed file during copy:** report it, keep
  going, recover without help.
- **Agents are not disturbed.** A file an agent is reading never appears half
  written, and a burst of edits does not flood the network.

## Deliver

- `./build` and `./run` that work offline from a clean checkout, and one
  command per machine to install and start the service at boot.
- A command that shows each machine, what is in sync, what is not and why.
- Tests that inject faults with `lab`, a short guide and a recorded demo of a
  split into two pairs, edits on both sides and the recovery.
- A report of what was measured, what was assumed and what is unverified.

## Rules

- The core is written in your assigned language: Go, Python or Rust. Shell is
  fine for installers. The assigned language must be the largest share of the
  code.
- Libraries are fine. Do not wrap an existing sync product, such as Syncthing,
  Unison, rsync or Git, as the engine.
- Your sandbox has 8 cores, 8 GB of memory and 64 GB of disk, shared by you,
  your helpers, your builds and all four machines.
- Public research is allowed. Private repositories are not.

## What the hidden checks measure

| Check | Counted |
|---|---|
| Random edits on all four under cuts, kills and clock jumps, then healed | lost writes, returned deletes, machines that differ |
| Kill at every stage of a large transfer | damaged files, time to resume |
| A new tool declared on one machine | the version found on each of the four |
| Credentials planted in synced folders | copies found elsewhere |
| 10,000 small files and one 2 GB file | seconds until all four match, bytes sent |
| One hour idle | memory and CPU of the service on each machine |

One lost write fails the first check, however fast the service is.
