# TypeScript

1. Find the consuming package, its tsconfig, runtime and lockfile. Trace external data through validation and narrowing before changing a shared type. Preserve the distinction between an absent field and an explicit null.
2. Check the smallest affected project using its type-check script or local `tsc --noEmit -p PATH` where supported. Passing source filenames directly can bypass the project configuration.
3. Run a focused test in the actual runtime. Transpiling or stripping types alone gives no type-check evidence. For a standalone file without a checker, report runtime and static coverage separately.
4. Check numeric sorting, integer precision and equality of object keys when relevant. For async changes test rejection and completion order. Exercise callers that consume exported types and the built module format.
