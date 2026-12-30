#!/bin/sh
# Fuzz every fuzz target of the root module, one after the other.
#
# usage: scripts/fuzz.sh [duration [package...]]
#
# duration is what each target is fuzzed for, in whole hours, minutes and
# seconds as go test takes them, such as 90s or 1h30m (default: $FUZZTIME,
# else the shortest that is allowed, see below). The packages default to ./..., so a new
# target is fuzzed without a change here. GOMAXPROCS limits the number of
# fuzzing processes.
#
# go test's fuzzing takes an input for a hang only after a fixed time: 10s in
# Go 1.26, 60s in Go 1.27. A run that ends before that passes, and the hang is
# missed without a word. So the duration must be at least three times that
# limit, 30s with Go 1.26 and 180s otherwise; a shorter one is refused. A hang
# first met within the limit of a target's end is still missed.
#
# $FUZZMINIMIZETIME is go test's -fuzzminimizetime (default: 100x). go test's
# own default lets one input be minimized for up to 60s, which in a run as
# short as these leaves little of it for fuzzing.
#
# A target that fails does not stop the others. The exit status is 1 if one
# has failed, if a package does not compile, or if no target is found at all.
# A target that does not get past its seeds in the duration has failed, too:
# nothing of it has been fuzzed.
# Go writes a new failing input to testdata/fuzz/<Target>/ in the package
# directory; its path and content are printed. Commit that file with the fix:
# go test then runs it as a seed.

set -u
duration=${1:-${FUZZTIME:-}}
minimize=${FUZZMINIMIZETIME:-100x}
[ $# -gt 0 ] && shift
[ $# -gt 0 ] || set -- ./...

cd "$(dirname "$0")/.." || exit 1
root=$(pwd -P)
tmp=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp"' EXIT
trap 'exit 130' HUP INT PIPE TERM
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

: >"$tmp/summary"
failed=0
running=

# End go test and all that it has started. The list of processes is taken once:
# whatever asks for it starts processes of its own.
end_children() {
	ps -A -o pid= -o ppid= >"$tmp/ps"
	awk -v root=$$ '
		{ parent[$1] = $2 }
		END {
			for (pid in parent) {
				above = parent[pid]
				for (depth = 0; depth < 100 && above != root && above in parent; depth++)
					above = parent[above]
				if (above == root) print pid
			}
		}' "$tmp/ps" >"$tmp/children"
	while read -r child; do
		kill "$child" 2>/dev/null
	done <"$tmp/children"
}

# Stopped from outside, such as by a time limit: say how far the run got.
stopped() { # exit-status
	trap '' INT TERM HUP PIPE
	end_children
	echo
	if [ -n "$running" ]; then
		echo "fuzz: stopped while running $running; its output is above"
		if grep -q 'Failing input written to' "$tmp/out"; then
			failing_input "$tmp/out" "$dir"
		fi
	fi
	echo "fuzz: summary of the $(($(wc -l <"$tmp/summary"))) of $total targets that finished"
	cat "$tmp/summary"
	exit "$1"
}
trap 'stopped 129' HUP
trap 'stopped 130' INT
trap 'stopped 141' PIPE
trap 'stopped 143' TERM

while IFS=$tab read -r name pkg dir; do
	echo "fuzz: running $name in $pkg for $duration"
	running="$name in $pkg"
	rm -f "$tmp/status"
	: >"$tmp/out"
	# The output is shown as it comes, so that it is there even if this
	# script is killed. In the background and waited for, so that a signal
	# is handled at once. -fuzz takes exactly one target.
	{
		go test -run '^$' -fuzz "^$name\$" -fuzztime "$duration" \
			-fuzzminimizetime "$minimize" "$pkg" </dev/null
		echo $? >"$tmp/status"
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
	echo "$line"
	echo "$line" >>"$tmp/summary"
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
