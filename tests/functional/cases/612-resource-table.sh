#!/bin/sh
# Test: what the kernel has for a service with each scheduling, limit, NUMA
# and cgroup setting, as a table. A row is a service with the settings
# named; its command is test-sandbox (tests/functional/probes/sandbox),
# which reads each value back in the service's main process and in a child of
# it. Each row is read three times: in the first run, in the run after a
# restart, and by the service's reload-command. The rows of the second half
# are systemd units, through slinit-systemd-convert.
#
# want: "OP=VALUE", VALUE one of several with "|". "child/OP=VALUE" where the
# child's value is another one.

_probe=${SANDBOX_PROBE:-/usr/bin/test-sandbox}
_sd=${SANDBOX_SERVICES:-/etc/slinit.d}
_out=${SANDBOX_OUT:-/run/612}
[ -x "$_probe" ] || skip_case "no test-sandbox in the image"
# The case mounts it (612-resource-table.d/system-init): not a skip.
[ -e /sys/fs/cgroup/cgroup.controllers ] || {
    assert_eq "none" "cgroup v2" "what /sys/fs/cgroup is"
    test_summary
    exit 1
}
[ -d /sys/devices/system/node/node1 ] || skip_case "one NUMA node only"
mkdir -p "$_out"
chmod 1777 "$_out"

# wait_done FILE N: until the probe has written it N times.
wait_done() {
    _i=0
    while [ $_i -lt 150 ]; do
        [ -e "$1" ] && [ "$(grep -cx done "$1")" -ge "$2" ] && return 0
        sleep 0.1
        _i=$((_i + 1))
    done
    _TESTS_RUN=$((_TESTS_RUN + 1))
    _TESTS_FAILED=$((_TESTS_FAILED + 1))
    echo "FAIL: $1: the probe did not finish: $(cat "$_out/ctl" "$1" 2>/dev/null)"
    return 1
}

# check WHAT FILE N WANTS: the Nth writing of FILE.
check() {
    wait_done "$2" "$3" || return
    for _w in $4; do
        _op=${_w%%=*}
        case "$_op" in child/*) continue ;; esac
        for _who in "" child/; do
            _want=${_w#*=}
            if [ -n "$_who" ]; then
                for _c in $4; do
                    [ "${_c%%=*}" = "child/$_op" ] && _want=${_c#*=}
                done
            fi
            _got=$(awk -v n="$3" -v k="$_who$_op=" '$0 == "done" { b++; next }
                b == n - 1 && index($0, k) == 1 { print substr($0, length(k) + 1); exit }' "$2")
            _TESTS_RUN=$((_TESTS_RUN + 1))
            case "|$_want|" in
            *"|$_got|"*) echo "OK: $1: $_who$_op: $_got" ;;
            *)
                _TESTS_FAILED=$((_TESTS_FAILED + 1))
                echo "FAIL: $1: $_who$_op: want $_want, got '$_got'"
                ;;
            esac
        done
    done
}

ops() {
    for _w in $1; do
        case "$_w" in child/*) ;; *) printf ' %s' "${_w%%=*}" ;; esac
    done
}

# readings NAME WANTS: the three of them, the service left running.
readings() {
    slinitctl --system start "612-$1" > "$_out/ctl" 2>&1
    check "$1" "$_out/$1.main" 1 "$2"
    slinitctl --system restart "612-$1" > "$_out/ctl" 2>&1
    check "$1, restarted" "$_out/$1.main" 2 "$2"
    slinitctl --system reload-signal "612-$1" > "$_out/ctl" 2>&1
    check "$1, reload-command" "$_out/$1.reload" 1 "$2"
}

stop() {
    slinitctl --system stop "612-$1" > /dev/null 2>&1
}

# service NAME SETTINGS WANTS: settings separated by ";", wants by spaces.
service() {
    {
        echo "type = process"
        echo "restart = no"
        echo "command = $_probe -o $_out/$1.main -main -stay$(ops "$3")"
        echo "reload-command = $_probe -o $_out/$1.reload -main$(ops "$3")"
        echo "$2" | tr ';' '\n' | sed 's/^ *//'
    } > "$_sd/612-$1"
}

row() {
    service "$1" "$2" "$3"
    readings "$1" "$3"
    stop "$1"
}

# unit NAME LINES WANTS: the same of a systemd unit.
unit() {
    mkdir -p "$_out/units"
    {
        echo "[Service]"
        echo "ExecStart=$_probe -o $_out/$1.main -main -stay$(ops "$3")"
        echo "ExecReload=$_probe -o $_out/$1.reload -main$(ops "$3")"
        echo "$2" | tr ';' '\n' | sed 's/^ *//'
    } > "$_out/units/612-$1.service"
    slinit-systemd-convert --verbose "$_out/units/612-$1.service" > "$_sd/612-$1" 2> "$_out/$1.convert"
    readings "$1" "$3"
    stop "$1"
}

# coredump_filter: 0x10 (ELF headers) is up to the kernel's configuration.
_plain="schedattr=other,0 nice=0 ioprio=0,0|0,4|2,4 mempolicy=0 timerslack=50000 thp-disable=0 ksm=0|EINVAL persona=0x0
    self:oom_score_adj=0 self:coredump_filter=00000033|00000023 status:Cpus_allowed_list=0-3 status:Mems_allowed_list=0-1"
_plaincg="cg:cpu.weight=100 cg:cpu.max=max,100000 cg:cpu.idle=0 cg:cpuset.cpus= cg:cpuset.mems= cg:memory.min=0 cg:memory.low=0
    cg:memory.high=max cg:memory.max=max cg:memory.swap.max=max cg:pids.max=max"

row none "" "$_plain"
# cpu.idle: a file only of a cgroup with the controllers, which one setting asks for.
row none-slice "slice = system.slice; cgroup-cpu-weight = 100; cgroup-memory-max = max; cgroup-pids-max = max; cgroup-setting = cpuset.cpus.partition member" "$_plain $_plaincg"

# --- CPUs, nodes, scheduling
row affinity "cpu-affinity = 1" "status:Cpus_allowed_list=1"
row affinity-list "cpu-affinity = 0,2-3" "status:Cpus_allowed_list=0,2-3"
row affinity-cpuset "slice = system.slice; cgroup-cpuset-cpus = 2-3; cpu-affinity = 1-2" "status:Cpus_allowed_list=2
    cg:cpuset.cpus=2-3"
row numa-bind "numa-mempolicy = bind; numa-nodes = 1" "mempolicy=2,1"
row numa-interleave "numa-mempolicy = interleave; numa-nodes = 0-1" "mempolicy=3,0,1"
row numa-preferred "numa-mempolicy = preferred; numa-nodes = 1" "mempolicy=1,1"
row numa-many "numa-mempolicy = preferred-many; numa-nodes = 0-1" "mempolicy=5,0,1"
row numa-weighted "numa-mempolicy = weighted-interleave; numa-nodes = 0-1" "mempolicy=6,0,1"
row numa-local "numa-mempolicy = local" "mempolicy=4"
row fifo "sched-policy = fifo; sched-priority = 50" "schedattr=fifo,50,reset child/schedattr=other,0"
row rr-inherited "sched-policy = rr; sched-priority = 10; sched-reset-on-fork = no" "schedattr=rr,10"
row fifo-nobody "sched-policy = fifo; sched-priority = 5; sched-reset-on-fork = no; run-as = nobody" "schedattr=fifo,5"
row batch "sched-policy = batch; nice = 5" "schedattr=batch,0,reset nice=5 child/schedattr=batch,0"
row idle "sched-policy = idle" "schedattr=idle,0,reset child/schedattr=idle,0"
row other "sched-policy = other; nice = -3" "schedattr=other,0 nice=-3"
row deadline "sched-policy = deadline; sched-runtime = 1ms; sched-deadline = 5ms; sched-period = 10ms" "schedattr=deadline,1000000,5000000,10000000,reset
    child/schedattr=other,0"
# sched-reset-on-fork = no: the kernel refuses such a process a child and a
# thread, so the probe, which has threads, cannot run as one. The start does
# not depend on either (the runner's threads are not under the policy), so it
# never fails, and the service is there with the policy (6).
_dl="log-type = file\nlogfile = $_out/dl.log\nsched-policy = deadline\nsched-runtime = 1ms\nsched-deadline = 5ms\nsched-period = 10ms\nsched-reset-on-fork = no"
printf 'type = process\nrestart = no\n%b\ncommand = /bin/sh -c "read l < /proc/self/stat; echo $$l >> %s; exec sleep 600"\n' \
    "$_dl" "$_out/dl.stat" > "$_sd/612-dl"
printf 'type = process\nrestart = no\n%b\ncommand = /bin/sh -c "echo up > %s; (:); echo forked >> %s"\n' \
    "$_dl" "$_out/dl.fork" "$_out/dl.fork" > "$_sd/612-dl-fork"
_up=0
: > "$_out/dl.stat"
for _i in 1 2 3 4 5 6 7 8 9 10; do
    slinitctl --system start 612-dl > "$_out/ctl" 2>&1
    _n=0
    while [ "$(grep -c . "$_out/dl.stat")" -lt "$_i" ] && [ $_n -lt 50 ]; do sleep 0.1; _n=$((_n + 1)); done
    [ $_n -lt 50 ] || { cat "$_out/ctl"; cat "$_out/dl.log"; break; }
    _up=$((_up + 1))
    stop dl
done
assert_eq "$_up, $(awk '{ print $41 }' "$_out/dl.stat" | sort | uniq -c | tr -s ' ')" "10,  10 6" "deadline-kept: ten starts, each with the policy"
slinitctl --system start 612-dl-fork > /dev/null 2>&1
wait_for_service 612-dl-fork STOPPED 10
assert_eq "$(cat "$_out/dl.fork")" "up" "deadline-kept: no child"

# --- what the process has
row process "nice = -5; oom-score-adj = -500; timer-slack-nsec = 1000; coredump-filter = 0x7f; personality = x86" "nice=-5
    self:oom_score_adj=-500 timerslack=1000 self:coredump_filter=0000007f persona=0x8"
row io-realtime "ioprio = realtime:3" "ioprio=1,3"
row io-idle "ioprio = idle" "ioprio=3,0|3,7"
row io-low "ioprio = be:6" "ioprio=2,6"
row memory "memory-thp = never; memory-ksm = yes" "thp-disable=1 ksm=1"
row limits "rlimit-cpu = 3600:7200; rlimit-fsize = 1048576:unlimited; rlimit-data = 1073741824:2147483648; rlimit-stack = 4194304:67108864
    rlimit-core = 0:unlimited; rlimit-rss = 4096:8192; rlimit-nproc = 500:600; rlimit-nofile = 512:2048; rlimit-memlock = 65536:131072
    rlimit-as = 68719476736:137438953472; rlimit-locks = 7:8; rlimit-sigpending = 9:10; rlimit-msgqueue = 1000:2000
    rlimit-nice = 25:30; rlimit-rtprio = 3:4; rlimit-rttime = 500000:unlimited" "rlimit:cpu_time=3600,7200
    rlimit:file_size=1048576,unlimited rlimit:data_size=1073741824,2147483648 rlimit:stack_size=4194304,67108864
    rlimit:core_file_size=0,unlimited rlimit:resident_set=4096,8192 rlimit:processes=500,600 rlimit:open_files=512,2048
    rlimit:locked_memory=65536,131072 rlimit:address_space=68719476736,137438953472 rlimit:file_locks=7,8
    rlimit:pending_signals=9,10 rlimit:msgqueue_size=1000,2000 rlimit:nice_priority=25,30 rlimit:realtime_priority=3,4
    rlimit:realtime_timeout=500000,unlimited"
row memlock "run-as = nobody; rlimit-memlock = 65536" "mlock:32=ok mlock:256=ENOMEM"
row memlock-none "run-as = nobody; rlimit-memlock = unlimited" "mlock:32768=ok"
row rtprio "run-as = nobody; rlimit-rtprio = 20" "fifo:21=EPERM fifo:20=ok"
row rtprio-none "run-as = nobody; rlimit-rtprio = 0" "fifo:1=EPERM"

# --- its cgroup
_cgset="cgroup-cpu-weight = 250; cgroup-cpu-max = 50000 100000; cgroup-cpuset-cpus = 1-2; cgroup-cpuset-mems = 1
    cgroup-memory-min = 1M; cgroup-memory-low = 2M; cgroup-memory-high = 96M; cgroup-memory-max = 128M; cgroup-swap-max = 0
    cgroup-pids-max = 64; cgroup-setting = memory.oom.group 1"
_cgwant="cg:cpu.weight=250 cg:cpu.max=50000,100000 cg:cpuset.cpus=1-2 cg:cpuset.mems=1 status:Cpus_allowed_list=1-2
    status:Mems_allowed_list=1 cg:memory.min=1048576 cg:memory.low=2097152 cg:memory.high=100663296 cg:memory.max=134217728
    cg:memory.swap.max=0 cg:pids.max=64 cg:memory.oom.group=1"
row cgroup "slice = system.slice; $_cgset" "$_cgwant"
row cgroup-path "cgroup = /sys/fs/cgroup/612/path; $_cgset" "$_cgwant"
row cpu-idle "slice = system.slice; cgroup-setting = cpu.idle 1" "cg:cpu.idle=1"
# Not in every kernel: there, the start says so.
row cgroup-more "slice = system.slice; cgroup-setting = cpu.uclamp.min 20; cgroup-setting = cpu.uclamp.max 60; cgroup-hugetlb = 2MB 8M
    cgroup-io-weight = 200" "cg:cpu.uclamp.min=20.00|ENOENT cg:cpu.uclamp.max=60.00|ENOENT cg:hugetlb.2MB.max=8388608|ENOENT
    cg:io.weight=default,200|ENOENT"
_log=$(grep -a "612-cgroup-more" /run/slinit/catch-all.log 2>/dev/null)
for _f in cpu.uclamp.min hugetlb.2MB.max io.weight; do
    grep -q "^cg:$_f=ENOENT" "$_out/cgroup-more.main" 2>/dev/null &&
        assert_contains "$_log" "$_f" "cgroup-more: that $_f is not there is told"
done

# A setting taken out of the file is gone with the next run, also from a
# cgroup.
_all="nice = -5; oom-score-adj = -500; timer-slack-nsec = 1000; coredump-filter = 0x7f; personality = x86; ioprio = realtime:3
    memory-thp = never; numa-mempolicy = bind; numa-nodes = 1; sched-policy = batch"
service dropped "slice = system.slice; $_cgset; $_all" "$_plain $_plaincg"
slinitctl --system start 612-dropped > "$_out/ctl" 2>&1
wait_done "$_out/dropped.main" 1
service dropped "slice = system.slice" "$_plain $_plaincg"
slinitctl --system reload 612-dropped > "$_out/ctl" 2>&1
assert_eq "$?" 0 "the description is read again: $(cat "$_out/ctl")"
slinitctl --system restart 612-dropped > "$_out/ctl" 2>&1
check "dropped" "$_out/dropped.main" 2 "$_plain $_plaincg"
stop dropped

# set-property: at once, and until the next start.
_run="cg:cpu.weight=250 cg:cpu.max=50000,100000 cg:memory.high=100663296 cg:memory.max=134217728 cg:pids.max=64
    status:Cpus_allowed_list=1-2"
_now="cg:cpu.weight=50 cg:cpu.max=25000,100000 cg:memory.high=max cg:memory.max=201326592 cg:pids.max=max
    status:Cpus_allowed_list=2"
service setprop "slice = system.slice; $_cgset" "$_run"
slinitctl --system start 612-setprop > "$_out/ctl" 2>&1
check "setprop" "$_out/setprop.main" 1 "$_run"
slinitctl --system set-property 612-setprop CPUWeight=50 CPUQuota=25% MemoryHigh=infinity MemoryMax=192M TasksMax=infinity \
    AllowedCPUs=2 > "$_out/ctl" 2>&1
assert_eq "$?" 0 "set-property: $(cat "$_out/ctl")"
slinitctl --system reload-signal 612-setprop > "$_out/ctl" 2>&1
check "setprop, set" "$_out/setprop.reload" 1 "$_now"
slinitctl --system restart 612-setprop > "$_out/ctl" 2>&1
check "setprop, restarted" "$_out/setprop.main" 2 "$_run"
stop setprop

# --- systemd units
_pages=$(($(awk '/^MemTotal:/ { print $2 }' /proc/meminfo) / 4))
unit u-cpu "CPUWeight=50; CPUQuota=50%; AllowedCPUs=1-2; AllowedMemoryNodes=1; TasksMax=77" "cg:cpu.weight=50 cg:cpu.max=50000,100000
    status:Cpus_allowed_list=1-2 status:Mems_allowed_list=1 cg:pids.max=77"
unit u-quota "CPUQuota=150%; CPUQuotaPeriodSec=10ms; CPUWeight=idle; TasksMax=77; TasksMax=infinity" "cg:cpu.max=15000,10000 cg:cpu.idle=1"
unit u-memory "MemoryMin=512K; MemoryLow=16M; MemoryHigh=50%; MemoryMax=1.5G; MemorySwapMax=0" "cg:memory.min=524288
    cg:memory.low=16777216 cg:memory.high=$((_pages * 5000 / 10000 * 4096)) cg:memory.max=1610612736 cg:memory.swap.max=0"
unit u-unlimited "MemoryLow=infinity; MemoryHigh=infinity; MemoryMax=64M; MemoryMax=infinity; MemorySwapMax=infinity" "cg:memory.low=max
    cg:memory.high=max cg:memory.max=max cg:memory.swap.max=max"
# Without CPUSchedulingResetOnFork= it is slinit's default, and a note says so.
unit u-fifo "CPUSchedulingPolicy=fifo; CPUSchedulingPriority=30" "schedattr=fifo,30,reset child/schedattr=other,0"
assert_contains "$(cat "$_out/u-fifo.convert")" "in systemd they keep the policy" "u-fifo: the other default is told"
unit u-rr-no "CPUSchedulingPolicy=rr; CPUSchedulingPriority=7; CPUSchedulingResetOnFork=no" "schedattr=rr,7"
unit u-fifo-reset "CPUSchedulingPolicy=fifo; CPUSchedulingResetOnFork=yes" "schedattr=fifo,1,reset child/schedattr=other,0"
unit u-process "Nice=-7; OOMScoreAdjust=-900; TimerSlackNSec=5us; CoredumpFilter=default private-file-backed; Personality=x86; IOSchedulingClass=idle
    CPUAffinity=0 2; NUMAPolicy=bind; NUMAMask=1; MemoryKSM=yes" "nice=-7 self:oom_score_adj=-900 timerslack=5000 self:coredump_filter=00000037
    persona=0x8 ioprio=3,4|3,0 status:Cpus_allowed_list=0,2 mempolicy=2,1 ksm=1"
unit u-limits "LimitNOFILE=1024:4096; LimitMEMLOCK=64K:infinity; LimitRTPRIO=5; LimitCPU=1h; LimitNICE=-5; LimitRTTIME=200ms; LimitSTACK=8M
    LimitCORE=infinity; LimitNPROC=300:400; LimitAS=64G" "rlimit:open_files=1024,4096 rlimit:locked_memory=65536,unlimited
    rlimit:realtime_priority=5,5 rlimit:cpu_time=3600,3600 rlimit:nice_priority=25,25 rlimit:realtime_timeout=200000,200000
    rlimit:stack_size=8388608,8388608 rlimit:core_file_size=unlimited,unlimited rlimit:processes=300,400
    rlimit:address_space=68719476736,68719476736"

# What was said, for a row that failed.
[ "$_TESTS_FAILED" -eq 0 ] || grep -a "612-" /run/slinit/catch-all.log 2>/dev/null | tail -n 60

test_summary
