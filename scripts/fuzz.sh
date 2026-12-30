#!/bin/sh
# Fuzz every fuzz target of the root module, one after the other.
#
# usage: scripts/fuzz.sh [duration [package...]]
#
# duration is what each target is fuzzed for, as go test's -fuzztime takes it
# (default: $FUZZTIME, else 30s). The packages default to ./..., so a new
# target is fuzzed without a change here. GOMAXPROCS limits the number of
# fuzzing processes.
#
# $FUZZMINIMIZETIME is go test's -fuzzminimizetime (default: 100x). go test's
# own default lets one input be minimized for up to 60s, which in a run as
# short as these leaves little of it for fuzzing.
#
# A target that fails does not stop the others. The exit status is 1 if one
# has failed, if a package does not compile, or if no target is found at all.
# Go writes a new failing input to testdata/fuzz/<Target>/ in the package
# directory; its path and content are printed. Commit that file with the fix:
# go test then runs it as a seed.

set -u
duration=${1:-${FUZZTIME:-30s}}
minimize=${FUZZMINIMIZETIME:-100x}
[ $# -gt 0 ] && shift
[ $# -gt 0 ] || set -- ./...

cd "$(dirname "$0")/.." || exit 1
root=$(pwd -P)
tmp=$(mktemp -d) || exit 1
trap 'rm -rf "$tmp"' EXIT
trap 'exit 130' INT TERM
tab=$(printf '\t')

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
echo "fuzz: $total targets, $duration each, $(go env GOVERSION)"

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
while IFS=$tab read -r name pkg dir; do
	echo "fuzz: running $name in $pkg for $duration"
	# -fuzz takes exactly one target.
	if go test -run '^$' -fuzz "^$name\$" -fuzztime "$duration" \
		-fuzzminimizetime "$minimize" "$pkg" >"$tmp/out" 2>&1 </dev/null; then
		result=pass
	else
		result=FAIL
		failed=$((failed + 1))
		cat "$tmp/out"
		failing_input "$tmp/out" "$dir"
	fi
	execs=$(sed -n 's/^fuzz: .*execs: \([0-9][0-9]*\).*/\1/p' "$tmp/out" | tail -n 1)
	line="$result $name $pkg duration=$duration execs=${execs:-unknown}"
	echo "$line"
	echo "$line" >>"$tmp/summary"
done <"$tmp/targets"

echo
echo "fuzz: summary"
cat "$tmp/summary"
if [ "$failed" -ne 0 ]; then
	echo "fuzz: $failed of $total targets failed" >&2
	exit 1
fi
echo "fuzz: all $total targets passed"
