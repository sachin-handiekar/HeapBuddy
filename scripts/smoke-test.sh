#!/usr/bin/env bash
# Runs a built heapbuddy binary the way a user would: analyzes a dump on the
# command line, then starts the server, loads the web UI and uploads the dump.
#
# Usage: scripts/smoke-test.sh path/to/heapbuddy path/to/dump.hprof
#        scripts/smoke-test.sh --url http://host:port path/to/dump.hprof
#
# The second form tests a server that is already running.
set -euo pipefail

bin=
url=http://127.0.0.1:${PORT:-18080}
if [ "$1" = --url ]; then
  url=$2
  shift
else
  bin=$1
fi
dump=$2
tmp=$(mktemp -d)

server=
finish() {
  status=$?
  if [ -n "$server" ]; then
    kill "$server" 2>/dev/null || true
    wait "$server" 2>/dev/null || true
  fi
  if [ "$status" -ne 0 ]; then
    echo "Smoke test failed."
    cat "$tmp/server.log" 2>/dev/null || true
  fi
  rm -rf "$tmp"
}
trap finish EXIT

if [ -n "$bin" ]; then
  "$bin" analyze "$dump" >"$tmp/analyze.txt"
  grep -q 'HEAP SUMMARY' "$tmp/analyze.txt"
  "$bin" serve --addr "${url#http://}" >"$tmp/server.log" 2>&1 &
  server=$!
fi

for _ in $(seq 50); do
  curl -sf "$url/healthz" >/dev/null && break
  sleep 0.2
done

# The page, and a script it refers to (-a: the page contains control characters).
curl -sSf "$url/" >"$tmp/index.html"
script=$(grep -aoE '/assets/[A-Za-z0-9_.-]+\.js' "$tmp/index.html" | head -n 1)
curl -sSf "$url$script" >"$tmp/script.js"
test -s "$tmp/script.js"

curl -sSf --form "file=@$dump" "$url/api/analyze" >"$tmp/result.json"
id=$(sed -E 's/.*"id":"([^"]+)".*/\1/' "$tmp/result.json")
curl -sSf "$url/api/report/$id" >"$tmp/report.json"
grep -qE '"totalObjects":[1-9]' "$tmp/report.json"
# Loads the reference graph from its cache file.
curl -sSf "$url/api/reports/$id/leaks/detail" >"$tmp/leaks.json"
grep -q '"rootChain":\[{' "$tmp/leaks.json"

echo "Smoke test passed."
