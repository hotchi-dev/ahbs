# Starters

What a session's project begins with, one folder for each language. They only save the
first minutes: a program that says hello, a test, and a Makefile with the same targets
everywhere.

| Target | Does |
|---|---|
| `build` | what `./build` calls. It needs no network |
| `test`, `check`, `fmt` | tests, linters and types, format |
| `vendor` | fetches the libraries and puts them where the build finds them without a network |

Everything in them may be changed or thrown away. `sh starter/test.sh LANGUAGE` tries one
inside the sandbox image.
