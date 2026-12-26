---
name: writing-tests-that-can-fail
description: Write or review tests so a regression actually turns them red. Use when adding tests, judging a green run, recording goldens or fixtures, or finding tests that skip, assert nothing, or share the code's wrong assumption.
---

# Writing tests that can fail

A green test is evidence only if it would have been red with the bug present.
Before trusting or adding a test, ask what change to the product code turns it
red, then try that change.

## Mutation check

Break the code on purpose and watch the test fail. For a new test, revert the
fix in a scratch copy, run the test, expect red, restore. Never do this in the
tree you will commit.

A test that only checks data it built itself cannot fail. Call the code.

## Test through the public interface

1. Call the module or API the way its callers do. Assert a returned value, an
   error, or a state change read back through the public interface.
2. Keep private helpers out of the assertions. Use fakes at external boundaries
   and check the observable effect. Assert call order only when that order is
   part of the contract.
3. Reorder internal work without changing behavior. The test should stay green.
   Then break the contract and check that the same test goes red.

For a three-attempt limit, use a fake service that succeeds on the third
attempt and expect the result. Then let it succeed on the fourth and expect an
error.

## Derive expected values independently

Work out the expected result from the specification, independent math or a
captured response from the reference system. Keep production helpers out of it.
Copying the formula makes both sides agree on the same wrong answer.

If a 10% discount is capped at $5, expect $5 on a $60 order. Remove the cap in
a scratch copy and check that the test fails when the operation returns $6.

## Fixtures from real payloads

A fixture written from memory encodes your assumption. If the code shares it,
the test proves nothing.

- Capture the payload from the real system once, strip secrets and commit it.
- Note when and from what version it was captured.
- Make unknown shapes fail loudly. A fake with a default answer hides drift.
- Name the branch the fixture must reach and assert the signal that proves it.

## Skip is not pass

A skipped test reports no evidence. Treat a skip as a failure unless its reason
is listed. Report skipped counts next to passed counts. A test that is not run
by CI is decoration.

## Never record in CI

Record mode rewrites the expected output from the code under test, so a run
that records always passes.

- Record deliberately, locally, and review the golden diff like code.
- Refuse record mode when `CI` is set.
- A missing golden fails the test. It never skips or writes silently.
- Block outbound network in tests.

## Report

For each new or reviewed test, state the mutation tried and its result, the
fixture's origin, skipped counts, and whether record mode was used.

Based in part on
[mattpocock/skills `tdd`](https://github.com/mattpocock/skills/blob/bbadaa631c37af594e5a05c9cefacd9956136b18/skills/engineering/tdd/SKILL.md) (MIT).
