---
name: algorithm-checks
description: Validate search, ordering, scheduling and optimization code when a plausible answer can still be wrong. Use when implementing an algorithm or isolating a wrong result, missed state or tie-breaking regression.
---

# Verify an algorithm

1. State the objective, legal transitions and tie rules. Identify which details of a partial solution can change its future options. Merge two states only when discarding one cannot improve the answer.
2. Work one small example by hand before editing. Include a case where a locally attractive choice loses or two events coincide. Trace the first decision where the implementation differs.
3. For small inputs, compare against independent exhaustive enumeration or a direct simulation. Keep the oracle simple and separate from production helpers. Shrink a disagreement to the smallest case that still fails, then retain it as a regression test.
4. Verify a boundary and a property implied by the contract, such as invariance to a harmless renaming. Check the worst-case work and storage against the input limits. Stop once evidence covers the contract and the known failure.
