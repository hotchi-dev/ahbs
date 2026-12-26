# Tasks

| Task | Build | Languages |
|---|---|---|
| [`route`](route/README.md) | a simulator that plans and replays Minecraft journeys through four worlds, imports real saves and can be driven from Java | TypeScript, Rust, Python |
| [`infra`](infra/README.md) | a command-line tool that keeps AI agent sessions going when their machine dies, for six agent apps on four Linux distributions | Go, Python, Rust |

The launcher gives a contestant its task folder, [`RULES.md`](../RULES.md), the
guides and the [care package](../care/START_HERE.md).

To add a task, make a folder with a `README.md` that says who it is for, what
to build, what counts as correct, what to deliver and what the hidden checks
measure. Then add it to [`round.json`](../round.json). Set `kvm` if sessions
start micro VMs.
