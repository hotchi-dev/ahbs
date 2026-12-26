---
name: property-based-testing
description: Design, review, and debug property-based tests for generated inputs and state transitions. Use for codecs, parsers, normalizers, comparators, numeric code, and other behavior with a contract that holds across a domain.
---

# Property-based testing

## 1. Choose a property that can fail

Read the public contract and test through the interface that owns it. Write the rule in one sentence, including the domain and any exceptions. Choose a property a plausible product defect would violate. A simple independent oracle, a roundtrip with canonicalization, or a state invariant can expose bugs that a type check or a no-crash assertion misses.

If behavior worth testing is coupled to I/O, look for a pure calculation, a value constructed before delivery, or a state transition you can observe with the existing test seam. Keep example tests for specific interactions and ambiguous behavior that needs exact expected values. See the [property catalog and test seams](references/properties.md).

## 2. Design generators for the contract

1. Reuse the project's test library, helpers, and runner. Check the manifest and nearby tests. If a new dependency would help, state the property it would let you test and follow the project's dependency policy and the requested scope. See the [framework guide](references/frameworks.md).
2. Encode valid ranges and relationships in the generator. For dependent fields, draw the first value and derive the second generator from it. Reserve filters for constraints that are hard to express constructively and check whether rejection prevents useful coverage.
3. Generate boundary values, meaningful combinations, and ordinary inputs. Keep explicit examples for known corners and regressions. Give invalid inputs their own property when the contract specifies rejection.
4. Use the framework's randomness and shrinking. Keep each trial isolated from clocks, network, and shared mutable state unless the harness controls them explicitly. Match example counts and timing budgets to the cost of exercising the behavior.

## 3. Verify the assertion and its reach

1. Run the focused property suite. Read the result for rejected cases, skips, and evidence that important states or branches are reached. Inspect setup, assumptions, and exception handling for paths that bypass the assertion.
2. Check the oracle for shared logic with the implementation. Comparing a result with itself is vacuous. Calling the operation twice can test determinism if the contract requires it and the calls can produce different results.
3. Use a known counterexample or a narrow mutation in a scratch copy to show the test fails for the intended reason. Restore the correct code and run the suite again. Follow [writing-tests-that-can-fail](../writing-tests-that-can-fail/SKILL.md).

## 4. Triage and preserve a failure

Capture the shrunk case, assertion, and framework replay data or command. Replay with fresh state. Check the specification, documented preconditions, and type domain before changing code or narrowing a generator.

- When an in-domain case violates the contract, report the expected and actual behavior and keep a regression case.
- When the generator violates a precondition, fix the domain and add a separate rejection test if rejection is part of the contract.
- When the assertion claims a stronger guarantee than the contract, correct the property. If the contract is ambiguous, identify the decision the maintainer needs to make.
- When the case will not replay, investigate shared state, timing, and external randomness before classifying it.

Report the property, generated domain, fixed examples, focused test result, and any observed blind spots.

## Sources

This skill adapts Trail of Bits' property selection, generation, review, and failure-triage guidance. It condenses the framework catalog, adds Hotchi verification guidance, and omits plugin packaging. The adapted skill directory is licensed under CC BY-SA 4.0. [Upstream at 149d7b21f4067765b82e67029730b42d228ef4b4](https://github.com/trailofbits/skills/tree/149d7b21f4067765b82e67029730b42d228ef4b4/plugins/property-based-testing) · [CC BY-SA 4.0](https://creativecommons.org/licenses/by-sa/4.0/) · [License notice](LICENSE)
