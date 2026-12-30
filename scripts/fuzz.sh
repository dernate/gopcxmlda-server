#!/bin/sh
# Fuzz every fuzz target of the root module, one after the other.
#
# usage: scripts/fuzz.sh [duration [package...]]
#
# Each target is fuzzed for duration, in whole h, m and s such as 90s or 1h30m
# (default: $FUZZTIME, else the shortest allowed). The packages default to
# ./..., so a new target needs no change here. $FUZZMINIMIZETIME is go test's
# -fuzzminimizetime (default: 100x; go test's own, 60s for one input, leaves
# little of a short run for fuzzing).
#
# go test takes an input for a hang only after 10s (Go 1.26) or 60s (1.27), and
# a run that ends before that passes. So a duration below three times that
# limit is refused. A hang first met within the limit of a target's end is
# still missed.
#
# A failing target does not stop the others. The exit status is 1 if one has
# failed or did not get past its seeds, if a package does not compile, or if no
# target is found. The path and content of a new failing input are printed:
# commit that file with the fix, go test then runs it as a seed.
#
# On HUP, INT, PIPE or TERM the script says on stderr which target was running
# and what the finished ones gave, and exits with 128 + the signal. It ends no
# process: Ctrl-C reaches the whole foreground group, a CI runner ends the
# processes of its step, and a go test that is left over ends by itself after
# its duration.

set -u
duration=${1:-${FUZZTIME:-}}
minimize=${FUZZMINIMIZETIME:-100x}
[ $# -gt 0 ] && shift
[ $# -gt 0 ] || set -- ./...

cd "$(dirname "$0")/.." || exit 1
root=$(pwd -P)
tmp=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp"' EXIT
running=
total=?
: >"$tmp/summary"

stopped() { # exit-status
	# Nothing below may raise the trap again: the output may be closed.
	trap '' HUP INT PIPE TERM
	{
		echo
		echo "fuzz: stopped${running:+ while running $running}"
		echo "fuzz: summary of the $(($(wc -l <"$tmp/summary"))) of $total targets that finished"
		cat "$tmp/summary"
	} >&2
	exit "$1"
}
trap 'stopped 129' HUP
trap 'stopped 130' INT
trap 'stopped 141' PIPE
trap 'stopped 143' TERM
tab=$(printf '\t')

# The engine's limit for one input. An unknown version gets the longer one.
goversion=$(go env GOVERSION) || exit 1
case $goversion in
go1.26 | go1.26[!0-9]*) limit=10 ;;
*) limit=60 ;;
esac
least=$((3 * limit))

# Print a duration such as 1h30m in seconds; fail for any other form.
seconds() {
	rest=$1
	sum=0
	while [ -n "$rest" ]; do
		number=${rest%%[hms]*}
		case $number in '' | *[!0-9]*) return 1 ;; esac
		[ "$number" != "$rest" ] || return 1
		unit=${rest#"$number"}
		unit=${unit%"${unit#?}"}
		rest=${rest#"$number$unit"}
		case $unit in h) factor=3600 ;; m) factor=60 ;; *) factor=1 ;; esac
		# A leading 0 would make the number octal.
		number=${number#"${number%%[!0]*}"}
		sum=$((sum + ${number:-0} * factor))
	done
	echo "$sum"
}

duration=${duration:-${least}s}
if ! length=$(seconds "$duration"); then
	echo "fuzz: duration $duration: give it in whole hours, minutes and seconds, such as 90s or 1h30m" >&2
	exit 1
fi
if [ "$length" -lt "$least" ]; then
	echo "fuzz: $duration per target is too short with $goversion: an input that hangs is" >&2
	echo "fuzz: reported only after ${limit}s, so a shorter run can pass with a hang in it." >&2
	echo "fuzz: give at least ${least}s, or run with GOTOOLCHAIN=go1.26.<patch> (30s)." >&2
	exit 1
fi

# Every target is found before the first one is run.
if ! go list -f "{{.ImportPath}}$tab{{.Dir}}" "$@" >"$tmp/packages"; then
	echo "fuzz: go list failed" >&2
	exit 1
fi

: >"$tmp/targets"
while IFS=$tab read -r pkg dir; do
	if ! go test -run '^$' -list '^Fuzz' "$pkg" >"$tmp/list" 2>&1 </dev/null; then
		cat "$tmp/list" >&2
		echo "fuzz: cannot list the fuzz targets of $pkg" >&2
		exit 1
	fi
	grep '^Fuzz' "$tmp/list" >"$tmp/names"
	while read -r name; do
		printf '%s\t%s\t%s\n' "$name" "$pkg" "$dir" >>"$tmp/targets"
	done <"$tmp/names"
done <"$tmp/packages"

total=$(($(wc -l <"$tmp/targets")))
if [ "$total" -eq 0 ]; then
	echo "fuzz: no fuzz target found in $*" >&2
	exit 1
fi
echo "fuzz: $total targets, $duration each, $goversion"

# Print the failing input that go test has just written, if it has.
failing_input() { # output-file package-dir
	sed -n 's/^ *Failing input written to //p' "$1" >"$tmp/inputs"
	if ! [ -s "$tmp/inputs" ]; then
		echo "fuzz: no new input was written; see the output above (a seed fails, or the run itself did)"
		return
	fi
	while read -r input; do
		file=$2/$input
		echo "fuzz: new failing input: ${file#"$root"/}"
		echo "----- content -----"
		cat "$file"
		echo "----- the same file in base64 (base64 -d restores it) -----"
		base64 <"$file"
		echo "----- end -----"
	done <"$tmp/inputs"
}

failed=0
while IFS=$tab read -r name pkg dir; do
	echo "fuzz: running $name in $pkg for $duration"
	running="$name in $pkg"
	rm -f "$tmp/status"
	: >"$tmp/out"
	# The output is shown as it comes, so that it is there even if this
	# script is killed. In the background and waited for, because a signal
	# is handled only after a command in the foreground has ended. The exit
	# status is that of go test, not of tee. -fuzz takes exactly one target.
	{
		go test -run '^$' -fuzz "^$name\$" -fuzztime "$duration" \
			-fuzzminimizetime "$minimize" "$pkg" </dev/null
		# The folder is gone if the script has been stopped.
		echo $? 2>/dev/null >"$tmp/status"
	} 2>&1 | tee "$tmp/out" &
	wait $!

	execs=$(sed -n 's/^fuzz: .*execs: \([0-9][0-9]*\).*/\1/p' "$tmp/out" | tail -n 1)
	note="execs=${execs:-unknown}"
	result=pass
	if [ "$(cat "$tmp/status" 2>/dev/null)" != 0 ]; then
		result=FAIL
		failing_input "$tmp/out" "$dir"
	elif grep -Eq '(gathering baseline coverage|testing seed corpus):' "$tmp/out" &&
		! grep -q 'now fuzzing with' "$tmp/out"; then
		# go test passes, but nothing has been fuzzed.
		result=FAIL
		seeds=$(sed -n 's/^fuzz: .*: \([0-9][0-9]*\/[0-9][0-9]*\) completed.*/\1/p' "$tmp/out" | tail -n 1)
		note="not fuzzed, still on the seeds (${seeds:-?}): give it more time"
	fi
	[ "$result" = pass ] || failed=$((failed + 1))
	line="$result $name $pkg duration=$duration $note"
	echo "$line" >>"$tmp/summary"
	echo "$line"
	running=
done <"$tmp/targets"

echo
echo "fuzz: summary"
cat "$tmp/summary"
if [ "$failed" -ne 0 ]; then
	echo "fuzz: $failed of $total targets failed" >&2
	exit 1
fi
echo "fuzz: all $total targets passed"
