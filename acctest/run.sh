#!/bin/sh
# Runs the acceptance tests side by side, one process per test. Usage: ./run.sh [jobs] [name regexp]
# Each test has its own panel and Postgres container; tests can't share a process, so go test -parallel does not help.
cd "$(dirname "$0")" || exit 1
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
export out
go test -c -o "$out/acc.test" . || exit 1
"$out/acc.test" -test.list "${2:-.}" | grep '^Test' >"$out/tests"
xargs -P "${1:-4}" -n 1 sh -c '
  if "$out/acc.test" -test.run "^$0\$" -test.timeout 8m >"$out/$0.log" 2>&1; then echo "ok   $0"; touch "$out/$0.ok"; else echo "FAIL $0"; fi' <"$out/tests"
bad=0
while read -r t; do
  [ -e "$out/$t.ok" ] && continue
  bad=1
  echo "=== $t"
  sed -n '/^panic/,$p;/^--- FAIL/,$p' "$out/$t.log" 2>/dev/null | head -n 80
done <"$out/tests"
[ -s "$out/tests" ] || { echo "no tests matched"; bad=1; }
exit $bad
