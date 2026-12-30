#!/usr/bin/env bash
# Run from the Luminyra workspace root in a clean dev checkout.
set -euo pipefail
dest=$(mktemp -d)
trap 'rm -rf "$dest"' EXIT
for service in ward pier lark till mast bell murmur crate berth atoll beacon coffer weir; do
  (
    cd "$service/clients/typescript"
    npm ci --no-audit --no-fund
    npm pack --silent --pack-destination "$dest"
  )
done
(cd "crate/sdk/web" && ../../clients/typescript/node_modules/.bin/tsc -p tsconfig.json && npm pack --silent --pack-destination "$dest")
(cd "parley/clients/react" && pnpm install --frozen-lockfile && pnpm pack --pack-destination "$dest")
cp "tug/examples/luminyra/sdk/"*.mts "$dest"
cd "$dest"
npm init -y >/dev/null
npm install --no-fund --no-audit typescript@6 @types/node@24 oidc-client-ts@3 react@19 @types/react@19 ./*.tgz
./node_modules/.bin/tsc --types node --strict --target es2022 --module nodenext *.mts
node chat.mjs
node checkout.mjs
node oidc.mjs
node account.mjs
node inbox.mjs
node wait.mjs
node feed.mjs
