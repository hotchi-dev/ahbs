---
name: programming
description: Plan a feature or bug fix in Rust, Go, Python or TypeScript. Use when choosing the implementation order and the shortest reliable edit and test cycle. Skip for prose, configuration-only changes and read-only review.
---

# Change a program

1. Find the entry point, one caller and the nearest check. Write down what the caller should observe on one input that distinguishes the new behavior from the old. Reproduce the failure before editing when possible.
2. Follow the project’s pinned tools. Read only the guide for the code you will change. For a cross-language boundary, check the contract on both sides.

   - [Rust](references/rust.md)
   - [Go](references/go.md)
   - [Python](references/python.md)
   - [TypeScript](references/typescript.md)

3. Load a specialist only when it changes the next decision. For search, ordering, scheduling or optimization, use [algorithm-checks](../algorithm-checks/SKILL.md).
4. Make the smallest change that satisfies the caller. Run the focused check first. Fix the earliest actionable failure and rerun that check. If the symptom repeats, inspect the failing input and the first divergent value before trying another edit.
5. Check affected callers and required project gates. Stop when the contract and regression checks pass. Report the commands, observed outcomes and any unverified behavior. Leave unrelated refactors out.
