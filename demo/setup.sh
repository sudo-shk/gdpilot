#!/bin/sh
# Makes a copy of the test game with two bugs in it, for demo.tape to record.
set -eu
here=$(cd "$(dirname "$0")" && pwd)
dir=${1:?usage: setup.sh FOLDER}
mkdir -p "$dir"
cd "$here/../testdata/platformer"
cp main.gd main.tscn player.gd project.godot "$dir"
cp -r "$here/tests" "$dir"
cd "$dir"
sed -i 's/move_and_slide()/move_and_slid()/; s/-400\.0/-100.0/' player.gd
gdpilot check >/dev/null || true # import now, so the recording does not wait for it
