#!/bin/sh
# 628: sandbox-hooks: the ExecStartPre=, ExecStartPost= and ExecStopPost= of
# a confined systemd unit are confined as its ExecStart= is, but for a "+"
# line.

until_ok() { n=0; until "$@"; do n=$((n + 1)); [ "$n" -ge 200 ] && return 1; sleep 0.1; done; }
words() { tr '\n' ' ' < "$1" 2> /dev/null | sed 's/ $//'; }
full() { [ "$(wc -l < "/var/lib/628/$1" 2> /dev/null)" = 5 ]; }

slinitctl --system start test-628 > /dev/null 2>&1
assert_eq "$(slinitctl --system show test-628 | sed -n 's/^SandboxHooks=//p')" yes "the unit got sandbox-hooks"
until_ok full main
until_ok full post
slinitctl --system stop test-628 > /dev/null 2>&1

want="etc-read-only bnd-0000000000000020 nnp-1 seccomp-2 no-mkdir"
for f in main pre post stoppost; do
    assert_eq "$(words "/var/lib/628/$f")" "$want" "$f is confined"
done

# "+": outside the sandbox. Its state directory is not there yet.
mkdir -p /var/lib/628p
slinitctl --system start test-628p > /dev/null 2>&1
assert_eq "$(sed '/^bnd/d' /var/lib/628p/pre | tr '\n' ' ')" "etc-writable nnp-0 seccomp-0 mkdir " "a + line is not"
slinitctl --system stop test-628p > /dev/null 2>&1

test_summary
