# A container whose cgroup slinit may write. It shows as the root of a
# cgroup namespace, but it is not the kernel's root cgroup: as long as
# slinit itself was in it, a cgroup below could have no process as soon as a
# limit was asked for, and the service did not start.
#
# 38a writable; 38b the same with nothing limited at boot, and the first such
# service started through exec, with another exec session open: what exec
# starts must not sit where it keeps the controllers from being enabled. 38c
# not writable: there the service starts without its limit.

case "$RUNTIME" in
*podman*) RW="--systemd=always" ;;
*) RW="--security-opt writable-cgroups=true --cgroupns=private" ;;
esac
# shellcheck disable=SC2086
"$RUNTIME" run --rm $RW $CT_RUNOPTS "$BASE_IMAGE" sh -c \
    'grep -qw pids /sys/fs/cgroup/cgroup.controllers && mkdir /sys/fs/cgroup/probe' >/dev/null 2>&1 ||
    skip_case "no container with a writable cgroup and the pids controller here ($RW)"

N=slinit-ct-cg-$$
SVC=$(new_svcdir)
SVC2=$(new_svcdir)
trap 'ct_rm $N; ct_rm $N-late; ct_rm $N-ro; rm -rf "$SVC" "$SVC2"' EXIT

cat > "$SVC/boot" <<'EOS'
type = internal
restart = yes
waits-for: limited
waits-for: plain
EOS
cat > "$SVC/limited" <<'EOS'
type = process
command = /bin/sh -c "while :; do sleep 1; done"
slice = apps.slice
cgroup-pids-max = 20
EOS
cat > "$SVC/plain" <<'EOS'
type = process
command = /bin/sh -c "while :; do sleep 1; done"
EOS

in_ct() { "$RUNTIME" exec "$1" sh -c "$2" 2>&1; }
pid_of() { in_ct "$1" "slinitctl list" | sed -n "s/.* $2 (pid: \([0-9]*\)).*/\1/p"; }

# shellcheck disable=SC2086
ct_start $N "$SVC" $RW
ct_wait_ready $N
check $? "ready with a writable cgroup"
cg=$(in_ct $N "cat /proc/1/cgroup")
[ "$cg" = "0::/init.scope" ]
check $? "slinit is in init.scope (got: $cg)"
p=$(pid_of $N limited)
[ -n "$p" ]
check $? "the service with a limit runs: $(ct_logs $N | grep limited | head -2)"
cg=$(in_ct $N "cat /proc/${p:-none}/cgroup; cat /sys/fs/cgroup/apps.slice/limited/pids.max")
[ "$cg" = "0::/apps.slice/limited
20" ]
check $? "it is in its slice with its limit (got: $cg)"
cg=$(in_ct $N "cat /proc/$(pid_of $N plain)/cgroup")
[ "$cg" = "0::/init.scope" ]
check $? "a service without a cgroup is in init.scope (got: $cg)"
in_ct $N "slinitctl restart limited" >/dev/null && [ -n "$(pid_of $N limited)" ]
check $? "it comes back after a restart"
ms=$(ct_stop_ms $N 15)
ec=$(ct_exit_code $N)
[ "$ec" = "0" ] && [ "$ms" -lt 8000 ]
check $? "clean stop (exit $ec, ${ms}ms)"

cp "$SVC/limited" "$SVC/plain" "$SVC2/"
printf 'type = internal\nrestart = yes\nwaits-for: plain\n' > "$SVC2/boot"
printf 'cgroup-cpu-weight = 50\n' >> "$SVC2/limited"
# shellcheck disable=SC2086
ct_start $N-late "$SVC2" $RW
ct_wait_ready $N-late
check $? "ready with nothing limited"
"$RUNTIME" exec -d $N-late sleep 300
out=$("$RUNTIME" exec $N-late slinitctl start limited 2>&1)
check $? "a limited service started through exec ($out)"
cg=$(in_ct $N-late "cat /sys/fs/cgroup/apps.slice/limited/pids.max /sys/fs/cgroup/cgroup.procs; cat /sys/fs/cgroup/apps.slice/limited/cpu.weight 2>&1")
case "$(in_ct $N-late "cat /sys/fs/cgroup/cgroup.controllers")" in
*cpu\ *) want="20
50" ;;
*) want=20 cg=${cg%%
*} ;;
esac
[ "$cg" = "$want" ]
check $? "it has its limits, and the top cgroup no process (got: $cg)"
out=$(ct_logs $N-late | grep -i "without what\|could not be moved\|controllers")
[ -z "$out" ]
check $? "nothing is missing (got: $out)"

case "$RUNTIME" in
*podman*) ct_start $N-ro "$SVC" --systemd=false ;;
*) ct_start $N-ro "$SVC" ;;
esac
ct_wait_ready $N-ro && [ -n "$(pid_of $N-ro limited)" ]
check $? "with a read-only cgroup the service runs all the same"
ct_logs $N-ro | grep -q "'limited': started without what could not be set"
check $? "and the log says without what"

summary
