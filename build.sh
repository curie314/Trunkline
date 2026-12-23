#!/bin/sh
# Builds the interface, runs the tests, and makes release/trunkline.tar.gz.
set -eu
cd "$(dirname "$0")"
VERSION=${VERSION:-dev}
(cd web && npm ci && npm run build)
go vet ./...
go test ./...
for arch in amd64 arm64; do
  CGO_ENABLED=0 GOOS=linux GOARCH=$arch go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o "bin/trunkline-linux-$arch" .
done
rm -rf release
mkdir -p release/trunkline
cp -R bin docs install.sh compose.yaml compose.agent.yaml README.md TEST-QUEUE.md CHANGELOG.md SECURITY.md LICENSE release/trunkline/
cp docker/Dockerfile release/trunkline/Dockerfile
./scripts/third-party.sh > release/trunkline/THIRD-PARTY-LICENSES.txt
tar -C release -czf release/trunkline.tar.gz --owner=0 --group=0 trunkline
(cd release && sha256sum trunkline.tar.gz > SHA256SUMS)
echo "release/trunkline.tar.gz is ready (version $VERSION)"
