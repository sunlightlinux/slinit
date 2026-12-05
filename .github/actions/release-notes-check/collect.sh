#!/usr/bin/env bash
# Collects what the release-notes check shows the model: the CHANGELOG
# section of a tag and the commits since the tag before it.
#
# Usage: collect.sh TAG OUTPUT-FILE   (in a clone that has the tags)
# Exit 0: OUTPUT-FILE is written. Exit 3: there is nothing to ask, and
# the reason is on stdout as a line of Markdown. Other: a real error.
set -u
tag=${1:?usage: collect.sh TAG OUTPUT-FILE}
out=${2:?usage: collect.sh TAG OUTPUT-FILE}
MAX_BODY_BYTES=${MAX_BODY_BYTES:-1500}
MAX_FILES=${MAX_FILES:-12}
MAX_COMMITS=${MAX_COMMITS:-120}

git rev-parse -q --verify "$tag^{commit}" >/dev/null ||
	{ echo "collect: no such tag: $tag" >&2; exit 1; }
ver=${tag#v}
prev=$(git describe --tags --abbrev=0 --match 'v[0-9]*' "$tag^" 2>/dev/null) || prev=
if [ -z "$prev" ]; then
	echo "No tag before \`$tag\`: nothing to compare its notes with."
	exit 3
fi

# The section of this version: "## [1.2.3] - date", "## 1.2.3 — date".
section=$(git show "$tag:CHANGELOG.md" 2>/dev/null | awk -v v="$ver" '
	/^## / {
		if (on) exit
		h = $0; sub(/^## +\[?/, "", h)
		if (index(h, v) == 1 && substr(h, length(v) + 1, 1) !~ /[0-9.]/) { on = 1 }
	}
	on')
if [ -z "$section" ]; then
	echo "**\`CHANGELOG.md\` at \`$tag\` has no section for $ver.** The tag was cut without its notes."
	exit 3
fi

n=$(git rev-list --no-merges --count "$prev..$tag")
if [ "$n" -eq 0 ]; then
	echo "No commits between \`$prev\` and \`$tag\`."
	exit 3
fi

{
	echo "Release: $tag (previous: $prev), $n commits."
	echo
	echo "===== CHANGELOG SECTION ====="
	printf '%s\n' "$section"
	echo
	echo "===== COMMITS, oldest first ====="
	git rev-list --no-merges --reverse "$prev..$tag" | head -n "$MAX_COMMITS" |
		while read -r c; do
			echo
			git log -1 --format='--- %h %s' "$c"
			files=$(git diff-tree --no-commit-id --name-only -r "$c")
			echo "files: $(printf '%s\n' "$files" | head -n "$MAX_FILES" | tr '\n' ' ')$(
				t=$(printf '%s\n' "$files" | wc -l)
				[ "$t" -le "$MAX_FILES" ] || echo "(+$((t - MAX_FILES)) more)")"
			# The body without its trailers: who signed it off is not
			# what the model is asked about.
			git log -1 --format=%b "$c" | grep -vE '^(Signed-off-by|Change-Id|Co-authored-by):' |
				head -c "$MAX_BODY_BYTES"
		done
	[ "$n" -le "$MAX_COMMITS" ] || { echo; echo "(only the first $MAX_COMMITS of $n commits are included)"; }
} > "$out"
