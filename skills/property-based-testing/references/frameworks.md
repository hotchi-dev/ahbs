# Property-based testing frameworks

Match the project's installed framework and version. Look in test imports, manifests, and test runner configuration. Use the runner and replay convention the repository already uses.

| Language | Common framework | Starting point |
| --- | --- | --- |
| Python | Hypothesis | Compose `strategies`, use `@given` and `@example`, and capture the reproduction data emitted on failure. |
| TypeScript or JavaScript | fast-check | Wrap `fc.property` or `fc.asyncProperty` in `fc.assert`. Record the seed and path for replay. |
| Rust | proptest | Compose strategies and use `prop_assert!` for shrinkable failures. Check where the suite persists regressions. |
| Go | rapid | Use `rapid.Check` and draw dependent values within the same trial. When the repo uses Go fuzz tests with explicit invariants, follow its existing seed corpus and replay conventions. |
| Java | jqwik | Use `@Property` with `@ForAll` and preserve the reported seed when triaging. |
| Solidity | Echidna or Medusa | Use the project's contract harness and retain the generated sequence of calls for replay. |

## Stateful contract tests

1. Choose a persistent invariant, such as supply conservation across a modeled set of holders, or an operation-specific assertion, such as an exact modeled balance change on deposit.
2. Configure the harness so generated call sequences can establish the required state. For example, a deposit sequence needs initialized accounts, funds, and any required approvals.
3. Check the tool's coverage and counterexamples for evidence that the paths execute and state changes. A type bound such as nonnegativity for an unsigned integer cannot detect an incorrect balance calculation.
4. Keep the minimized sequence and record deployment parameters, actors, and tool version needed to replay it in the test harness.
