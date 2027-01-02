#!/bin/sh
# Run the same process driver in an isolated Linux pod without Python.
# Supply packfsd0, packfsd1, server1 and a verified fixture/ in the work dir.
set -eu
umask 077
nodes=$1 roots=$2 pairs=$3
case "$nodes" in 1|2|4|8) ;; *) exit 2 ;; esac
case "$roots" in 1|8) ;; *) exit 2 ;; esac
test "$pairs" -gt 0
for file in packfsd0 packfsd1 server1; do test -x "$file"; done
status=0
cmp -s packfsd0 packfsd1 || status=$?
test "$status" = 1
export PACKFS_FIXTURE="$PWD/fixture" PACKFS_PARALLEL_ROOTS="$roots"
trial() (
    dir=$(mktemp -d "$PWD/process.XXXXXXXX")
    export PACKFS_PARALLEL_STORE="$dir/data"
    export PACKFS_TOKEN="$(od -An -N24 -tx1 /dev/urandom | tr -d ' \n')"
    test "${#PACKFS_TOKEN}" = 48
    pids= PACKFS_NODES=
    cleanup() {
        for pid in $pids; do kill "$pid" 2>/dev/null || true; done
        wait
        rm -rf "$dir"
    }
    trap cleanup EXIT
    for i in $(seq 1 "$nodes"); do
        port=$((19200+i))
        ./packfsd"$1" -listen "127.0.0.1:$port" -store disk -data "$PACKFS_PARALLEL_STORE" 2>"$dir/$i.log" &
        pids="$pids $!"
        PACKFS_NODES="$PACKFS_NODES http://127.0.0.1:$port"
    done
    export PACKFS_NODES
    for i in $(seq 1 "$nodes"); do
        tries=0
        until nc -z 127.0.0.1 "$((19200+i))" 2>/dev/null; do
            tries=$((tries+1))
            test "$tries" -lt 100
            sleep 0.02
        done
    done
    for pid in $pids; do kill -0 "$pid"; done
    ./server1 -test.run '^TestProcessLoad$' -test.timeout 2m >"$dir/result"
    grep '^{' "$dir/result"
)
for pair in $(seq 1 "$pairs"); do
    for pos in 0 1; do
        trial "$(((pair+pos-1)%2))"
    done
done
