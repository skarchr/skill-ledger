#!/bin/sh
# Points the Homebrew formula at a release.
# Usage: TAG=v0.2.0 scripts/update-formula.sh path/to/skle.rb
# Reads that release's checksums.txt from the current directory.
set -eu

formula=$1
work_dir=$(mktemp -d)
trap 'rm -rf "$work_dir"' EXIT

sed -E "s#/v[^/]+/skle_v[^_]+_#/${TAG}/skle_${TAG}_#" "$formula" >"$work_dir/urls.rb"
awk '
	NR == FNR { sum[$2] = $1; next }
	/^ *url / { file = $0; sub(/.*\//, "", file); sub(/".*/, "", file) }
	/^ *sha256 / {
		if (!(file in sum)) { print "no checksum for " file > "/dev/stderr"; exit 1 }
		sub(/"[0-9a-f]+"/, "\"" sum[file] "\"")
	}
	{ print }
' checksums.txt "$work_dir/urls.rb" >"$work_dir/skle.rb"
cat "$work_dir/skle.rb" >"$formula"
