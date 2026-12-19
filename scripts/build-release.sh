#!/bin/sh
set -eu

version=${VERSION:-dev}
output_dir=${OUTPUT_DIR:-dist}

mkdir -p "$output_dir"

for platform in darwin/amd64 darwin/arm64 linux/amd64 linux/arm64; do
	os=${platform%/*}
	arch=${platform#*/}
	name="skle_${version}_${os}_${arch}"
	build_dir=$(mktemp -d)
	CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -ldflags "-s -w -X github.com/skarchr/skill-ledger/internal/cli.version=$version" -o "$build_dir/skle" ./cmd/skle
	cp LICENSE README.md "$build_dir/"
	tar -C "$build_dir" -czf "$output_dir/$name.tar.gz" skle LICENSE README.md
	rm -rf "$build_dir"
done
