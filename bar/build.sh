#!/bin/sh
# Builds MacPump.app, the menu bar item, into the folder given as argument 1.
# It is an app bundle so that macOS shows the name MacPump in permission prompts.
set -eu
src=$(cd "$(dirname "$0")" && pwd)
app="${1:?usage: build.sh <destination folder>}/MacPump.app"
mkdir -p "$app/Contents/MacOS"
cp "$src/Info.plist" "$app/Contents/Info.plist"
swiftc -O "$src/MacPump.swift" -o "$app/Contents/MacOS/MacPump"
