# Python

1. Use the project interpreter and environment. Check where values enter from untyped callers. Capture the failure through that boundary before changing the implementation.
2. Run one test by node ID with `python -m pytest path/test_file.py::test_name -q` or the project’s unittest runner. For a standalone script run it against a small input with the selected interpreter. Importing it alone misses runtime failures.
3. Preserve the difference between absent, empty and zero values. Check repeat calls for shared mutable defaults, exhausted iterators and state retained across requests. Avoid a broad exception handler that hides the original failing input.
4. Run the neighboring tests and the configured static checks. For a CLI verify stdout, exit status and error behavior through the process boundary.
