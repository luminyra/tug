#!/usr/bin/env bash
# Run from the workspace root. Only replace the SDK modules under test.
set -euo pipefail
root=$PWD
dest=$(mktemp -d)
trap 'rm -rf "$dest"' EXIT
cp "tug/examples/luminyra/sdk/testdata/consumer_test.go" "$dest"
cd "$dest"
export GOWORK=off
go mod init example.com/consumer
for service in atoll beacon bell berth coffer crate fleet lark mast murmur parley pier quay till ward weir; do
  dir="$service/sdk"
  if [[ "$service" == beacon ]]; then dir=beacon; fi
  go mod edit "-replace=github.com/luminyra/$dir=$root/$dir"
done
go mod edit "-replace=github.com/luminyra/weir/sdk/meter=$root/weir/sdk/meter"
go mod tidy
go test -mod=readonly -count=1 -v ./...
