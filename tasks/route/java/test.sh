#!/usr/bin/env bash
# Compile the Java side and drive the stand-in simulator with it, or your own:
#   ./test.sh                          the stand-in
#   ./test.sh ./run serve SCENARIO     your program, with a flat world like the one
#                                      standin.py describes
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
javac --release 21 -Xlint:all -Werror -d "$out" "$here"/dev/hotchi/routesim/*.java "$here/SessionTest.java"
[[ $# -gt 0 ]] || set -- python3 "$here/standin.py"
java -cp "$out" SessionTest "$@"
