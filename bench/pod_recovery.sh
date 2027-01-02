#!/bin/sh
# Use a fresh private directory on each worker. Transfer only bundle/ contents
# to the second worker. Both workers have the same /work/fixture/*.ts inputs.
# Set server and client to absolute binary paths. No service outside loopback.
set -eu
umask 077
test -x "$server"
test -x "$client"
test ! -e cache && test ! -e node.err && test ! -e expected || exit 2
export PACKFS_TOKEN="$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')"
test "${#PACKFS_TOKEN}" = 48
export PACKFS_URL=http://127.0.0.1:19823 PACKFS_CACHE_DIR="$PWD/cache"
root=/team/app
prefix=packfs/v1/$(printf %s "$root" | sha256sum | cut -d ' ' -f1)
node() {
    "$server" -store disk -listen 127.0.0.1:19823 -data store >/dev/null 2>node.err &
    pid=$!
    trap 'kill "$pid" 2>/dev/null || true; wait "$pid" || true' EXIT
    tries=0
    until nc -z 127.0.0.1 19823 2>/dev/null; do
        tries=$((tries+1))
        test "$tries" -lt 100
        sleep 0.02
    done
    kill -0 "$pid"
}
stop() {
    kill "$pid"
    wait "$pid" || true
    trap - EXIT
}
cli() { "$client" --root "$root" "$@"; }
tool() { "$server" -store disk -data store "$@" >/dev/null; }
append() {
    node
    while test "$i" -lt "$1"; do
        printf 'edit-%04d\n' "$i" >src/value
        if test "$i" = 0; then
            cli upload src / --base 0 >res
        else
            cli sync src / --base "$base" --verify >res
        fi
        id=$(grep -o '"revision":"[0-9a-f]*"' res | cut -d '"' -f4)
        test "${#id}" = 32 && test "$base" != "$id" || exit 1
        echo "$id" >>ids
        base=$id
        i=$((i+1))
    done
    stop
}
if test "$1" = primary; then
    test -z "$(ls -A)"
    mkdir src
    cp /work/fixture/*.ts src/
    i=0 base=0
    append 20
    tool -backup-metadata "$root" -file base.zip
    append 40
    test "$(sort -u ids | wc -l)" -eq 40
    tool -backup-metadata "$root" -file delta.zip -base-file base.zip
    mkdir -p "bundle/store/$prefix"
    cp -R "store/$prefix/uploads" "bundle/store/$prefix/"
    cp base.zip delta.zip ids bundle/
    (
        cd bundle
        find store -type f | sort | xargs sha256sum >SHA256SUMS
        sha256sum base.zip delta.zip ids >>SHA256SUMS
    )
    echo 'primary ready'
elif test "$1" = target; then
    test ! -e "store/$prefix/head"
    sha256sum -c SHA256SUMS >/dev/null
    tool -restore-metadata "$root" -file delta.zip -base-file base.zip
    tool -check "$root" -verify-content
    sha256sum -c SHA256SUMS >/dev/null
    node
    cli revision list >history
    grep -o '"revision":"[0-9a-f]*"' history | cut -d '"' -f4 >reported
    awk '{a[NR]=$0} END {for(i=NR;i>=1;--i) print a[i]}' ids >expected
    cmp reported expected
    i=0
    while read -r id; do
        cli download / "out-$i" --revision "$id" >/dev/null
        printf 'edit-%04d\n' "$i" >expected
        cmp expected "out-$i/value"
        for f in /work/fixture/*.ts; do cmp "$f" "out-$i/${f##*/}"; done
        i=$((i+1))
    done <ids
    test "$i" = 40
    stop
    echo "verified $i"
else
    exit 2
fi
