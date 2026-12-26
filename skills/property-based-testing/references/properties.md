# Property catalog and test seams

Select properties whose failure establishes a concrete defect in the public contract. Combine independent checks when one property leaves a common defect undetected.

| Property | Example and limits |
| --- | --- |
| Roundtrip or inverse | `decode(encode(x)) == x` for lossless codecs. Compare with the canonical form or documented tolerance for lossy conversions. |
| Re-encode stability | `encode(decode(b)) == canonical(b)` when more than one encoding represents the same value. Generate accepted encodings, including equivalent forms. |
| Idempotence | `normalize(normalize(x)) == normalize(x)`. A constant output also satisfies it, so check meaningful content preservation when promised. |
| Independent oracle | Compare an optimized algorithm against an obvious small reference implementation. Check that both implementations do not share the rule or defect under review. |
| Cheap verification | For sorting, check ordering and multiset preservation. Check stability when the API promises it. |
| Algebraic law | Test identity, commutativity, or associativity only where the contract promises the law. Rounding and overflow can change the valid domain. |
| Monotonicity | Generate ordered pairs and verify output order where the operation promises it, including boundaries and ties. |
| Stateful invariant | Generate operations and arguments, update an independent model, and compare observable state after each step. Include transitions that can invalidate the invariant. |
| Error behavior | Generate malformed inputs against a decoder and catch only the specified error. Unexpected exceptions and incorrect partial results should fail. |

## Expose a property through a small seam

1. **Calculation mixed with I/O.** Test the pure transformation with generated data or use an existing injection point for the I/O. Keep an example test around delivery or persistence.
2. **String construction.** Assert against a structured value or use an independent parser when the format offers one. Generate delimiters, empty fields, and escaping cases the format accepts.
3. **In-place operation.** Snapshot the relevant input before the call. Compare input and result without changing the public signature.
4. **Implicit configuration.** Use an existing configuration or dependency injection point to vary bounds and modes. If the seam needs a product change, name the property it exposes and keep the change within the requested scope.

## Check what the generator actually reaches

- Draw dependent inputs directly. For an index into a nonempty list, draw the list first and then choose an index within its length.
- Pin important corners as explicit examples, such as empty input, duplicates, limits, Unicode, or numeric special values where the contract permits them.
- For state machines, record successful transitions and check that setup and preconditions permit the relevant operations. A test that only generates rejected calls provides little evidence about valid transitions.
- Treat shrinking as diagnostic help. A shrunk case must still meet the same preconditions and assert the same rule.
