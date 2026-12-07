#!/bin/bash
set -euo pipefail
source "$(dirname "$0")/common.sh"
ci_run 'TypeScript SDK install' 600 bash -c 'cd sdk/ts && npm ci --no-audit --no-fund'
ci_run 'TypeScript SDK source authoring, portability, types and tests' 600 bash -c 'cd sdk/ts && npm run test:portable && npm run typecheck && bun test'
ci_run 'Antigravity runtime TypeScript install, typecheck and build check' 300 bash -c 'cd integrations/antigravity && npm ci --no-audit --no-fund && npm run check:build'
# Run every integration package even when an earlier alphabetical package fails: one red package (for example a
# load-sensitive cache test) must not hide the results of the packages that follow. Failures are aggregated and the
# group still exits nonzero if any package failed.
package_failures=()
for package in integrations/*/package.json; do
  directory="${package%/package.json}"
  if ! ci_run "$directory tests" 300 bash -c 'cd "$1" && npm test' bash "$directory"; then
    package_failures+=("$directory")
  fi
done
if [ "${#package_failures[@]}" -gt 0 ]; then
  printf 'runtimes: %d integration package test suite(s) failed: %s\n' \
    "${#package_failures[@]}" "${package_failures[*]}" >&2
  exit 1
fi
ci_run 'Pinned OpenCode MCP isolation contract (fake model)' 300 node scripts/ci/opencode-contract.mjs
