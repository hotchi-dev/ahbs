#!/bin/sh
# Tries a starter as a contestant would, in a copy. Needs the tools of the sandbox image.
#   test.sh LANGUAGE [vendor]   with vendor it also adds a library, which needs a network
set -eu
from=$(cd "$(dirname "$0")/$1" && pwd)
to=$(mktemp -d)
trap 'rm -rf "$to"' EXIT
cp -r "$from/." "$to"
cd "$to"
git init -q . && git add -A
make help >/dev/null
./build
[ "$(./run)" = "hello, world" ]
make test
make check
make fmt
git diff --exit-code
if [ "${2:-}" = vendor ]; then
  case $1 in
  go) go get github.com/google/uuid@v1.6.0
      printf 'package main\n\nimport "github.com/google/uuid"\n\nvar _ = uuid.New\n' > lib.go ;;
  rust) cargo add -q itoa@1 ;;
  python) echo 'numpy>=2' >> requirements.txt
      printf 'import numpy\n\n\ndef test_numpy() -> None:\n    assert numpy.arange(3).sum() == 3\n' > tests/test_lib.py ;;
  typescript) bun add fflate@0.8.2 >/dev/null 2>&1
      printf 'import { expect, test } from "bun:test";\nimport { gunzipSync, gzipSync } from "fflate";\n\ntest("fflate", () => {\n  expect(gunzipSync(gzipSync(new Uint8Array([1])))[0]).toBe(1);\n});\n' > test/lib.test.ts ;;
  esac
  make vendor
  git add -A
  git -c user.name=x -c user.email=x@example.invalid commit -qm all
  clean=$(mktemp -d)
  git clone -q . "$clean/p"
  cd "$clean/p"
  # No network: a proxy that is not there.
  export HTTPS_PROXY=http://127.0.0.1:9 HTTP_PROXY=http://127.0.0.1:9 GOPROXY=off GOFLAGS=-mod=vendor CARGO_NET_OFFLINE=true
  HOME=$(mktemp -d) CARGO_HOME=$(mktemp -d) sh -c './build && make test'
fi
echo "$1 is fine"
