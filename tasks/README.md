# Tasks

| Task | Build | Languages |
|---|---|---|
| [`route`](route/README.md) | a simulator that plans and replays Minecraft journeys, imports real worlds and can be driven from Java | TypeScript, Rust, Python |
| [`infra`](infra/README.md) | a service that keeps agent and development environments in step on four Linux distributions | Go, Python, Rust |

Give a contestant the whole task folder and [`RULES.md`](../RULES.md), with the
assigned language in the prompt.

Not published yet: `lab`, the command that runs the four machines of `infra`,
and its example data.

To add a task, make a folder with a `README.md` that says who it is for, what
to build, what counts as correct, what to deliver and what the hidden checks
measure. Then add it to [`round.json`](../round.json). Set `kvm` if sessions
start micro VMs.
