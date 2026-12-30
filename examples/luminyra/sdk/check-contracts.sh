#!/usr/bin/env bash
# Verify each checked-in client against its service's user RPC allowlist.
set -euo pipefail
for service in ward till lark bell murmur berth crate; do
  echo "Checking $service"
  (
    cd "$service/clients/typescript"
    npm ci --no-audit --no-fund
    npm run check:generated
    NODE_PATH="$PWD/node_modules" node ../apple/Tools/generate.cjs --check
  )
  (
    cd "$service/clients/android/tool"
    npm install --no-audit --no-fund --no-package-lock
    npm run check
  )
done
