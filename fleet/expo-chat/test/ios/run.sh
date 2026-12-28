#!/bin/sh
# Compiles ios/Model and the arithmetic of the moon, which need no UIKit, with main.swift and runs it: any swiftc will do, also on Linux.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
swiftc -module-cache-path "$out/cache" "$here"/../../ios/Model/*.swift "$here/../../ios/Moon/MoonPicture.swift" "$here/main.swift" -o "$out/test"
"$out/test" "$here/boxes.txt"
