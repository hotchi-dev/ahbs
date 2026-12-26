# Tools

Suggestions, not a list to work through. `/opt/ahbs/versions.txt` has what is
installed. Everything else comes from your package manager.

## MCP servers

Every session has the same three, whatever its harness and language. Do not add others.
The time a call to `browser` or `docs` takes is not part of your 4 hours, up to two
minutes a call, as long as none of your models works meanwhile.

| Server | For |
|---|---|
| `browser` | opening your pages in Chromium: click, type, take screenshots, read the console. WebGL works |
| `docs` | current documentation of public libraries, from Context7. It answers questions about libraries, so ask nothing else there |
| `code` | asking the language servers of Go, Rust, Python and TypeScript: outline of a file, definition, every use, type and documentation, errors without a build. They start when you first ask, share one instance between you and your subagents, and stop after five minutes. The one for Rust can take 1 GB of memory |

T3 Code's own tools, such as `delegate_task` and `html_render`, are switched off,
although its notes to you mention them. Your harness's own tools and subagents
work as always.

## Any language

| For | Try |
|---|---|
| finding code and files | `rg`, `fdfind`, `git log -S` |
| JSON on the command line | `jq` |
| looking at a page you built | the `browser` server, and look at the screenshots yourself |
| measuring | `/opt/ahbs/clock app -- COMMAND`, `perf stat` where it works, your language's profiler |
| comparing two versions | `hyperfine`, or a loop that prints the median |
| checking a claim | a second, simpler implementation that is slow and obviously right |

## Per language

| Language | Speed | Tests | Checks |
|---|---|---|---|
| Rust | release builds, `rayon`, flat arrays | `cargo nextest`, `proptest` | `cargo clippy`, `cargo fmt` |
| Python | NumPy, Numba, `multiprocessing` | `pytest`, `hypothesis` | `uv`, `ruff`, `ty` |
| TypeScript | typed arrays, worker threads, Bun or Node | `bun test`, `fast-check` | `tsc` |
| Go | goroutines, `pprof`, fewer allocations | `go test -race -fuzz` | `go vet`, `staticcheck` |

## Route simulator

- Minecraft worlds are region files of compressed NBT. Test your reader against
  real chunks early, before you build on it.
- A graphics card may be there: look at `/dev/dri` and `vulkaninfo --summary`.
  WebGPU, WebGL and `wgpu` reach it. Your program must also start without one.
- For large terrain, look at instanced or greedy meshes, chunk streaming and
  levels of detail.

## Sessions that survive

- `lab` runs the four machines and breaks them on purpose:
  [tasks/infra/LAB.md](../tasks/infra/LAB.md).
- Read about leases, fencing tokens, write-ahead logs and quorums. Raft is one
  way, not the only one.
- Write down who may run a session, and when, before you write code.
