#!/usr/bin/env bash
# Hackathon study PDF. Usage:
#   study.sh render DIR             draw DIR/study.pdf, DIR/pages/*.png and the web page DIR/study.html, then check them
#   study.sh check DIR              check an existing DIR/study.pdf
#   study.sh round RESULTS DIR      read what `launch scores` left in RESULTS into DIR/runs.csv
#   study.sh peaks HOST ROOT DIR    read container traces under ROOT on HOST into DIR/container_peaks.csv
#   study.sh collect DIR ENTRIES SCORES CELLS [USAGE]   join the panel tables into DIR/runs.csv
#   study.sh test                   run the tests
set -euo pipefail
here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
export CGO_LDFLAGS_ALLOW='-l:libcairo.*'

usage() { sed -n '2,9s/^# \{0,1\}//p' "${BASH_SOURCE[0]}"; exit 2; }
need() { command -v "$1" >/dev/null || { echo "$1 is not installed ($2)" >&2; exit 1; }; }

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
build() { (cd "$here" && go build -o "$tmp/$1" "./$1"); }

case "${1:-}" in
render)
  [[ $# -eq 2 ]] || usage
  need pdftoppm poppler-utils; need fc-match fontconfig
  [[ $(fc-match -f '%{family}' Lato) == *Lato* ]] || { echo "the Lato font is not installed (fonts-lato)" >&2; exit 1; }
  build render
  "$tmp/render" -dir "$2"
  mkdir -p "$2/pages"
  rm -f "$2"/pages/page-*.png
  pdftoppm -r 190 -png "$2/study.pdf" "$2/pages/page"
  echo "wrote $2/study.pdf, $2/study.html and $2/pages/"
  ;;
check)
  [[ $# -eq 2 ]] || usage
  build render
  "$tmp/render" -dir "$2" -check
  ;;
round)
  [[ $# -eq 3 ]] || usage
  build gather
  "$tmp/gather" peaks "$2/sessions" >"$tmp/peaks.csv"
  mv "$tmp/peaks.csv" "$3/container_peaks.csv"
  "$tmp/gather" collect -dir "$3" -entries "$2/entries.csv" -scores "$2/scores.csv" -cells "$2/cells.csv" -usage "$2/usage" -traces "$2/sessions"
  ;;
peaks)
  [[ $# -eq 4 ]] || usage
  arch=$(ssh -o BatchMode=yes "$2" uname -m)
  case "$arch" in x86_64) arch=amd64 ;; aarch64) arch=arm64 ;; esac
  (cd "$here" && CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags='-s -w' -o "$tmp/gather" ./gather)
  # The binary arrives on stdin and is removed as soon as it has run.
  printf -v root %q "$3"
  # shellcheck disable=SC2029 # root is quoted here for the remote shell
  ssh -o BatchMode=yes "$2" "b=\$(mktemp) && cat >\"\$b\" && chmod 700 \"\$b\" && { \"\$b\" peaks $root; s=\$?; rm -f \"\$b\"; exit \$s; }" <"$tmp/gather" >"$tmp/peaks.csv"
  mv "$tmp/peaks.csv" "$4/container_peaks.csv"
  echo "wrote $(($(wc -l <"$4/container_peaks.csv") - 1)) traces to $4/container_peaks.csv"
  ;;
collect)
  [[ $# -eq 5 || $# -eq 6 ]] || usage
  build gather
  "$tmp/gather" collect -dir "$2" -entries "$3" -scores "$4" -cells "$5" ${6:+-usage "$6"}
  ;;
test) (cd "$here" && go vet ./... && go test ./...) ;;
*) usage ;;
esac
