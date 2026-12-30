#!/usr/bin/env bash
# Verify that the TypeScript, Swift and Kotlin clients of each service are what
# its contract generates, and that all services have the same generator. Their CI
# compares it with luminyra/.github, which tug dev does not sync.
set -euo pipefail
for service in atoll beacon bell berth coffer crate lark mast murmur till ward weir; do
  echo "Checking $service"
  for file in generate.mjs openapi.mjs runtime; do
    diff -r "atoll/clients/typescript/tool/$file" "$service/clients/typescript/tool/$file"
  done
  (
    cd "$service/clients/typescript"
    npm ci --ignore-scripts --no-audit --no-fund
    node tool/generate.mjs --check
  )
done
