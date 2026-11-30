# failure-action = exit / success-action = exit in a container: slinit
# is PID 1 of the container and exits, with the status the action asks
# for (systemd's FailureActionExitStatus= / SuccessActionExitStatus=),
# or, unset, the triggering service's own exit code. Until 4.6.0 the
# action was refused there ("cannot exit as PID 1") and the container
# ran on.
#
# A failure with no status to pass on (the command does not exist) is
# 255, never success, as systemd's EXIT_EXCEPTION. So is
# job-timeout-action = exit (systemd's JobTimeoutAction=, since 4.7.0)
# for a start that never reports ready.
#
# The boot keeps a long-running workload, so the container's exit code
# can only come from the action, not from a workload that finished.

N=slinit-ct-exitact-$$
SVC=$(new_svcdir)
trap 'ct_rm $N; rm -rf "$SVC"' EXIT

# job command ::: action lines ::: want
for round in \
    "sleep 1; exit 3:::failure-action = exit
failure-action-exit-status = 42:::42" \
    "sleep 1; exit 3:::failure-action = exit:::3" \
    "sleep 1; exit 0:::success-action = exit
success-action-exit-status = 5:::5" \
    "/nonexistent:::failure-action = exit:::255" \
    "exec sleep 600:::ready-notification = pipevar:READY_FD
job-timeout-sec = 2s
job-timeout-action = exit:::255"; do
    cmd=${round%%:::*}
    rest=${round#*:::}
    actions=${rest%%:::*}
    want=${rest##*:::}
    cat > "$SVC/boot" <<EOF
type = internal
depends-on: web
waits-for: job
EOF
    cat > "$SVC/web" <<EOF
type = process
command = /bin/sh -c "exec sleep 600"
EOF
    case $cmd in
    /*) command=$cmd ;;  # run directly: a command that cannot be run
    *) command="/bin/sh -c \"$cmd\"" ;;
    esac
    cat > "$SVC/job" <<EOF
type = process
command = $command
restart = no
$actions
EOF
    label=$(echo "$actions" | tr '\n' ' ')
    ct_start $N "$SVC"
    ct_wait_exit $N 20
    check $? "[$label] the container exited on the action"
    ec=$(ct_exit_code $N)
    [ "$ec" = "$want" ]; check $? "[$label] exit code $want (got $ec)"
    ct_rm $N
done

summary
