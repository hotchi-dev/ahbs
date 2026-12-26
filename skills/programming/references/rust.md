# Rust

1. Identify the crate, feature flags and target. Sketch who owns each value across the changed boundary. Prefer borrowed inputs and return owned results when the result outlives the source. Keep a mutable borrow local before reaching for a clone or interior mutability.
2. After changing types, run `cargo check -p PACKAGE` with the relevant features. Include `--tests` for test-only paths. For a standalone file use `rustc --edition 2021 --emit=metadata main.rs` with its actual edition and file name.
3. Resolve the first type or lifetime error at the boundary, then recheck. For async code inspect what stays borrowed across an await and where a lock is released. Preserve errors that callers distinguish.
4. Run the named test with `cargo test -p PACKAGE FILTER` and confirm a nonzero test count. For a standalone program compile and run it against the example. Exercise overflow and empty inputs when arithmetic or indexing changed. Follow the workspace’s formatting, Clippy and test commands for the affected targets.
