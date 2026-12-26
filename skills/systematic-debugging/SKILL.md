---
name: systematic-debugging
description: Reproduce, isolate, and verify fixes for bugs, failing tests, unexpected behavior, and performance regressions. Use when debugging needs a repeatable probe and evidence of the cause.
---

# Systematic debugging

Use this workflow for the current debugging task. Exclude session-wide
bootstrap hooks, visual companions, and multi-agent orchestration.

## 1. Reproduce the symptom

Before forming or narrowing hypotheses, build and run a minimal failing probe
through the relevant entry point. Use a focused test, a command with a small
fixture, or a replay of sanitized captured input. Make the probe assert the
reported symptom and record the command, exit status, and relevant redacted
output. Retain the original scenario so you can run it after the fix.

Remove inputs or setup steps one at a time and rerun to preserve the failure.
Pin time, random seeds, and dependencies where they affect the result. For
intermittent failures, bound the repeated trials and record failures per trial
count. For performance issues, compare a baseline under the same workload and
measure the reported metric. If no probe reproduces the symptom, report what
you tried and identify the missing evidence needed to resume.

## 2. Collect evidence

Capture the exact error, stack frames, input shape, revision, runtime, and
effective configuration relevant to the failure. Redact secrets before saving
or sharing output. Compare with a working case using the same probe where
possible. Record observed differences and mark any assumptions explicitly.

## 3. Isolate the first wrong boundary

Trace from the failing assertion toward the origin. Check the inputs, outputs,
and invariants at process, service, or function boundaries. Use a breakpoint or
small, identifiable temporary diagnostic and rerun the same probe. Check that
instrumentation leaves the original failure observable, especially for timing.

If there are known good and bad revisions, inputs, or configurations, bisect
the range with the probe. Keep unrelated variables fixed and track inconclusive
runs separately from good or bad ones. Identify the earliest observed
divergence and the contract it violates.

## 4. Test one hypothesis at a time

Write a cause and a prediction you can disprove. Change one variable using a
reversible experiment. Run the probe, compare the result with the prediction,
and restore the baseline. Use the results to rule causes in or out. Move on to
implementation when the evidence connects the cause to the original symptom.

## 5. Fix and verify

Turn the minimized probe into a regression check at the seam that exercises
the failure. Run it on the unfixed code and confirm it fails for the expected
reason. Use [Writing tests that can fail](../writing-tests-that-can-fail/SKILL.md).
If the test suite cannot reach the failure, keep the reproducible command as
verification and report the missing test coverage.

Apply the smallest fix at the causal boundary. If it fails, remove or isolate
the attempted change, reproduce again, and update the evidence before trying
another fix. After three failed fixes, pause changes and reassess the shared
assumptions, boundaries, and design. Raise any design decision that blocks
progress, with evidence from the attempts.

Remove temporary instrumentation and rerun the regression check, the original
scenario, and relevant project checks against the final changes. Read the fresh
command output, exit status, and failure and skip counts before claiming fixed.
For intermittent bugs, report the before and after counts under the same trial
conditions. Report the cause, the change, and the verification commands with
their observed outcomes. Call out any verification you cannot complete.

## Sources

- mattpocock/skills at `bbadaa631c37af594e5a05c9cefacd9956136b18`, MIT.
  [Diagnosing Bugs](https://github.com/mattpocock/skills/blob/bbadaa631c37af594e5a05c9cefacd9956136b18/skills/engineering/diagnosing-bugs/SKILL.md)
- obra/superpowers at `22f0b463e7a5e579904dd6211a520321035526f7`, MIT.
  [Systematic Debugging](https://github.com/obra/superpowers/blob/22f0b463e7a5e579904dd6211a520321035526f7/skills/systematic-debugging/SKILL.md) · [Verification Before Completion](https://github.com/obra/superpowers/blob/22f0b463e7a5e579904dd6211a520321035526f7/skills/verification-before-completion/SKILL.md)
