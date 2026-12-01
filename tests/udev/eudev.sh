#!/bin/sh
# eudev.sh — slinit's udev rules under the eudev Sunlight ships.
#
#   tests/udev/eudev.sh               # Void's eudev, in a throwaway container
#   EUDEV_IMAGE=... tests/udev/eudev.sh
#
# Why this exists: data/udev/rules.d is written for both udevs, but the
# one a developer's host runs is usually systemd-udevd, and the one
# Sunlight runs is eudev, which lags it in rule syntax. In 2026-12 a rule
# with TAG=="uaccess|xaccess-*" passed the unit tests, `udevadm verify`
# and `udevadm test` on a systemd 262 host, and matched nothing on eudev
# 3.2.14 (TAG== is a plain string compare there): the uaccess hotplug
# helper would have stopped running on every Sunlight machine. It was
# caught by hand, before a release. This runs the shipped rules through
# eudev's own `udevadm test` instead.
#
# The image is Void Linux's, since Sunlight is built on Void and its
# eudev template is Void's; the eudev version it installed is printed, to
# compare with pkgs/srcpkgs/eudev. Devices are the /sys/class/mem nodes
# every kernel has (null, zero, full, random, urandom), tagged by a test
# rule the way 70-slinit-uaccess.rules tags real ones. `udevadm test`
# runs no RUN program; it prints the ones a real event would run, which
# is what is checked.
#
# Checked, each as OK or FAIL:
#   - eudev reads every rule file without a warning about it;
#   - a uaccess device, and a device carrying each xaccess-<ID> tag
#     70-slinit-uaccess.rules adds (read from that file, so a new ID is
#     covered without editing this), gets the helper;
#   - eudev hands the helper the device's tags in TAGS;
#   - a device with any other tag does not get it, nor does an xaccess
#     tag of the administrator's own unless it sets SLINIT_XACCESS=1;
#   - and the harness can fail: with the old pattern rule put back in
#     73-slinit-seat-late.rules the uaccess and xaccess checks must fail,
#     and a key eudev does not know must be reported.

set -eu

HERE=$(cd "$(dirname "$0")" && pwd)
REPO=$(cd "$HERE/../.." && pwd)
IMAGE=${EUDEV_IMAGE:-ghcr.io/void-linux/void-glibc:latest}
RUNTIME=${CONTAINER_RUNTIME:-docker}

if [ "${EUDEV_INNER:-}" != 1 ]; then
	exec "$RUNTIME" run --rm \
		-e EUDEV_INNER=1 \
		-v "$REPO/data/udev/rules.d:/rules:ro" \
		-v "$HERE/eudev.sh:/eudev.sh:ro" \
		"$IMAGE" sh /eudev.sh
fi

# --- inside the container ----------------------------------------------------

if ! command -v udevadm >/dev/null 2>&1; then
	xbps-install -Sy eudev >/dev/null 2>&1 || {
		echo "FAIL: could not install eudev in $IMAGE"
		exit 1
	}
fi
echo "eudev: $(xbps-query eudev 2>/dev/null | sed -n 's/^pkgver: //p') (udevadm $(udevadm --version))"

RULES=/etc/udev/rules.d
run=0
failed=0
ok() { run=$((run + 1)); echo "OK: $*"; }
ko() { run=$((run + 1)); failed=$((failed + 1)); echo "FAIL: $*"; }

# install_rules [old]: the shipped rules, plus the test rule that tags the
# mem devices. "old" puts back the pattern rule eudev cannot match, for the
# self-check.
install_rules() {
	rm -f "$RULES"/*.rules
	mkdir -p "$RULES"
	cp /rules/*.rules "$RULES"/
	if [ "${1:-}" = old ]; then
		sed -i '/GOTO="slinit_access_run"$/d' "$RULES/73-slinit-seat-late.rules"
		sed -i 's|^ENV{MAJOR}!="", RUN{program}+=|TAG=="uaccess\|xaccess-*", ENV{MAJOR}!="", RUN{program}+=|' \
			"$RULES/73-slinit-seat-late.rules"
		# And a key eudev does not know, which the warning check must see.
		echo 'KERNEL=="zero", SLINIT_NO_SUCH_KEY="x"' >> "$RULES/71-slinit-seat.rules"
	fi
}

# tag_devices LINE...: the test rule, sorting before 73- as a package's
# own tagging rule would.
tag_devices() {
	printf '%s\n' "$@" > "$RULES/72-zz-slinit-test.rules"
}

# helper_runs DEV: whether eudev would run slinit-logind's helper for
# /sys/class/mem/DEV, and the test output in $out.
helper_runs() {
	out=$(udevadm test --action=add "/sys/class/mem/$1" 2>&1)
	printf '%s\n' "$out" | grep -q "^run: '/usr/bin/slinit-logind uaccess-device /dev/$1"
}

xaccess_ids=$(sed -n 's/.*TAG+="\(xaccess-[^"]*\)".*/\1/p' /rules/70-slinit-uaccess.rules | sort -u)
[ -n "$xaccess_ids" ] || { echo "FAIL: no xaccess tag found in 70-slinit-uaccess.rules"; exit 1; }

# check: every case; returns the number of failures through $failed.
check() {
	# Parse warnings: eudev names the file and line of a rule it cannot use.
	install_rules "${1:-}"
	tag_devices 'KERNEL=="zero", SUBSYSTEM=="mem", TAG+="uaccess"'
	warn=$(udevadm test --action=add /sys/class/mem/zero 2>&1 |
		grep -E "^(unknown key|invalid rule|.*(warning|error|ignoring|invalid)).*slinit[^ ]*\.rules:[0-9]+" || true)
	if [ -z "$warn" ]; then
		ok "eudev reads every rule file without a warning"
	else
		ko "eudev warns about a rule:"; printf '%s\n' "$warn" | sed 's/^/      /'
	fi

	# uaccess.
	if helper_runs zero; then
		ok "a uaccess device gets the helper"
	else
		ko "a uaccess device does not get the helper"
	fi

	# Each xaccess ID the shipped rules tag.
	for id in $xaccess_ids; do
		tag_devices "KERNEL==\"null\", SUBSYSTEM==\"mem\", TAG+=\"$id\""
		if helper_runs null; then
			ok "a device tagged $id gets the helper"
			if printf '%s\n' "$out" | grep -qx "TAGS=:$id:"; then
				ok "eudev gives the helper TAGS=:$id:"
			else
				ko "TAGS for a device tagged $id: $(printf '%s\n' "$out" | grep '^TAGS=' || echo none)"
			fi
		else
			ko "a device tagged $id does not get the helper"
		fi
	done

	# Neither an unrelated tag nor an administrator's xaccess tag alone.
	tag_devices 'KERNEL=="full", SUBSYSTEM=="mem", TAG+="notxaccess"' \
		'KERNEL=="random", SUBSYSTEM=="mem", TAG+="xaccess-local"' \
		'KERNEL=="urandom", SUBSYSTEM=="mem", TAG+="xaccess-local", ENV{SLINIT_XACCESS}="1"'
	if helper_runs full; then ko "a device with an unrelated tag gets the helper"; else ok "a device with an unrelated tag does not get the helper"; fi
	if helper_runs random; then ko "an administrator's xaccess tag without SLINIT_XACCESS gets the helper"; else ok "an administrator's xaccess tag without SLINIT_XACCESS does not get the helper"; fi
	if helper_runs urandom; then ok "an administrator's xaccess tag with SLINIT_XACCESS=1 gets the helper"; else ko "an administrator's xaccess tag with SLINIT_XACCESS=1 does not get the helper"; fi
}

check

# The self-check: with the pattern rule back, the uaccess and xaccess
# cases must fail, or this harness proves nothing about eudev.
echo "--- self-check: the old TAG==\"uaccess|xaccess-*\" rule must fail here"
real_run=$run real_failed=$failed
run=0 failed=0
check old > /tmp/selfcheck.log 2>&1 || true
want=$((1 + $(printf '%s\n' $xaccess_ids | wc -l)))
got=$(grep -cE '^FAIL: a (uaccess device|device tagged xaccess-[^ ]*) does not get the helper$' /tmp/selfcheck.log || true)
run=$real_run failed=$real_failed
if [ "$got" -eq "$want" ]; then
	ok "the harness fails the old rule ($got of $want helper checks)"
else
	ko "the harness passed the old rule: $got of $want helper checks failed"
	sed 's/^/      /' /tmp/selfcheck.log
fi
if grep -q '^FAIL: eudev warns about a rule' /tmp/selfcheck.log; then
	ok "the harness sees a key eudev does not know"
else
	ko "the harness missed a key eudev does not know"
	sed 's/^/      /' /tmp/selfcheck.log
fi

echo "$run checks, $failed failed"
[ "$failed" -eq 0 ]
