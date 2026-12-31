#!/bin/sh
# make-demo.sh: make a database of made-up data to try sucrose with.
#
#     ./make-demo.sh [-f] [file]        (file: demo.db by default)
#
# It builds ./sucrose, writes a year of AAPS-like data ending now (the generator
# is internal/store/demo_test.go), and adds the logins:
#   web user  alice, password demo-sucrose-1
#   API users phone (uploader) and parent (follower); their tokens are printed.
# It refuses to replace an existing file unless given -f. Needs Go.

set -e
force=
if [ "$1" = "-f" ]; then
    force=1
    shift
fi
db=${1:-demo.db}
shown=$db # as typed, for the run command when started in the repo root
here=$PWD
case $db in
/*) ;;
*) db=$PWD/$db ;;
esac
if [ -e "$db" ] && [ -z "$force" ]; then
    echo "$db exists; use ./make-demo.sh -f to replace it" >&2
    exit 1
fi
command -v go >/dev/null || { echo "make-demo.sh needs Go (https://go.dev/dl/)" >&2; exit 1; }

cd "$(dirname "$0")" # the repo root, where the Go code is
[ "$PWD" = "$here" ] || shown=$db
CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o sucrose ./cmd/sucrose
rm -f "$db" "$db-wal" "$db-shm"
DEMO_DB=$db go test -count=1 -run '^TestMakeDemo$' ./internal/store/ >/dev/null
./sucrose apiuser add -db "$db" phone uploader
./sucrose apiuser add -db "$db" parent follower
printf 'demo-sucrose-1\n' | ./sucrose webuser add -db "$db" alice

echo
echo "Made $shown. Run, in $PWD:"
echo "    ./sucrose serve -db $shown"
echo "and open http://127.0.0.1:8080/ (user alice, password demo-sucrose-1)."
