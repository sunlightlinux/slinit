#!/bin/sh
# Test: what each confinement setting refuses, and what it leaves working,
# as a table. A row is a service with the settings named; its command is
# test-sandbox (tests/functional/probes/sandbox), which attempts each
# operation in a process of its own and prints "OP=RESULT". Every row says
# which result is right, for what must be refused, for the other ways to
# the same thing (another system call, the 32-bit ABI, /proc/1/root, a
# mount or a namespace of the service's own), and for what must work.
#
# want: "OP=RESULT", RESULT one of several with "|".

_probe=${SANDBOX_PROBE:-/usr/bin/test-sandbox}
_sd=${SANDBOX_SERVICES:-/etc/slinit.d}
_out=${SANDBOX_OUT:-/run/606}
[ -x "$_probe" ] || skip_case "no test-sandbox in the image"
mkdir -p "$_out" /srv/606 /home/606 /opt/606
chmod 1777 /srv/606
echo secret > /srv/606/file
cp "$_probe" /srv/606/tool
if [ ! -d /dev/shm ]; then # not in the test image
    mkdir /dev/shm && mount -t tmpfs -o mode=1777 shm /dev/shm
fi

# row NAME SETTINGS WANTS: settings separated by ";", wants by spaces.
row() {
    _name=606-$1
    _ops=
    for _w in $3; do _ops="$_ops ${_w%%=*}"; done
    {
        echo "type = process"
        echo "restart = no"
        echo "log-type = file"
        echo "logfile = $_out/$1"
        echo "command = $_probe$_ops"
        echo "$2" | tr ';' '\n' | sed 's/^ *//'
    } > "$_sd/$_name"
    slinitctl --system start "$_name" > "$_out/$1.start" 2>&1
    _i=0
    while [ $_i -lt 100 ] && ! grep -qx done "$_out/$1" 2>/dev/null; do
        sleep 0.1
        _i=$((_i + 1))
    done
    if ! grep -qx done "$_out/$1" 2>/dev/null; then
        _TESTS_RUN=$((_TESTS_RUN + 1))
        _TESTS_FAILED=$((_TESTS_FAILED + 1))
        echo "FAIL: $1: the probe did not finish: $(cat "$_out/$1.start" "$_out/$1" 2>/dev/null)"
        return
    fi
    for _w in $3; do
        _op=${_w%%=*}
        _want=${_w#*=}
        _got=$(sed -n "s|^$_op=||p" "$_out/$1" | head -n 1)
        _TESTS_RUN=$((_TESTS_RUN + 1))
        case "|$_want|" in
        *"|$_got|"*) echo "OK: $1: $_op: $_got" ;;
        *)
            _TESTS_FAILED=$((_TESTS_FAILED + 1))
            echo "FAIL: $1: $_op: want $_want, got '$_got'"
            ;;
        esac
    done
}

# Without a setting everything goes through: a refusal below is the
# setting's, not the image's.
row none "" "create:/usr=ok create:/srv/606=ok read:/srv/606/file=ok run:/srv/606/tool=ok mount:/mnt=ok
    unshare:uts=ok clone:uts=ok clone3:uts=ok setns:uts=ok sched:1=ok sched-setattr=ok
    chmod-suid:/srv/606=ok fchmodat2-suid:/srv/606=ok|ENOSYS open-suid:/srv/606=ok openat2-suid:/srv/606=ok
    socket:2=ok socket:16=ok personality:8=ok mmap-wx=ok mprotect-x=ok shm-exec=ok settimeofday=ok adjtimex=ok
    clock-settime=EINVAL delete-module=ENOENT|ENOSYS syslog=ok swapoff=ENOENT iopl=ok sethostname=ok
    setdomainname=ok write:/proc/sys/kernel/panic=ok write:/sys/module/printk/parameters/time=ok mknod-block:/srv/606/blk=ok|ENXIO fds=none cap:CapEff,21=1
    userns-mount:/mnt=ok read-pid1root:/dev/kmsg=ok devtmpfs:/mnt,kmsg=ok"
umount /mnt 2>/dev/null

# --- file systems
row system-yes "protect-system = yes" "create:/usr=EROFS create:/etc=ok create:/srv/606=ok create:/run=ok create:/tmp=ok
    create-openat2:/usr=EROFS create-procroot:/usr=EROFS create-cwd:/usr=EROFS
    userns-umount:/usr=EINVAL|EPERM userns-remount-rw:/usr=EPERM userns-mount:/mnt=ok"
row system-full "protect-system = full" "create:/usr=EROFS create:/etc=EROFS create:/srv/606=ok create:/run=ok"
row system-strict "protect-system = strict" "create:/usr=EROFS create:/etc=EROFS create:/srv/606=EROFS create:/=EROFS
    create:/run=EROFS create:/tmp=EROFS create-procroot:/srv/606=EROFS create-cwd:/srv/606=EROFS
    write:/dev/null=ok write:/proc/self/comm=ok create:/dev/shm=ok"
row system-strict-rw "protect-system = strict; read-write-paths = /srv/606; private-tmp = yes" "create:/srv/606=ok
    create:/tmp=ok create:/var/tmp=ok create:/srv=EROFS create:/etc=EROFS"
row home-yes "protect-home = yes" "exists:/home/606=EACCES|ENOENT list:/root=0|EACCES create:/home=EROFS|EACCES create:/srv/606=ok"
row home-ro "protect-home = read-only" "exists:/home/606=ok create:/home/606=EROFS create:/root=EROFS create:/srv/606=ok"
row home-user "protect-home = yes; run-as = nobody" "exists:/home/606=EACCES|ENOENT read-pid1root:/home/606=EACCES
    userns-umount:/home=EINVAL|EPERM"
row home-tmpfs "protect-home = tmpfs" "exists:/home/606=ENOENT list:/home=0 create:/home=EROFS create:/srv/606=ok"
row ro-path "read-only-paths = /srv/606" "create:/srv/606=EROFS create-procroot:/srv/606=EROFS
    create-openat2:/srv/606=EROFS create-cwd:/srv/606=EROFS read:/srv/606/file=ok create:/srv=ok
    userns-umount:/srv/606=EINVAL|EPERM"
row ro-path-bind "read-only-paths = /srv/606; bind-paths = /srv/606:/mnt" "create:/srv/606=EROFS create:/mnt=ok"
row rw-hole "read-only-paths = /srv; read-write-paths = /srv/606" "create:/srv=EROFS create:/srv/606=ok"
row inaccessible "inaccessible-paths = /srv/606/file /opt/606" "read:/srv/606/file=EACCES|ok
    list:/opt/606=0|EACCES create:/opt/606=EROFS|EACCES create:/srv/606=ok"
row noexec "no-exec-paths = /srv" "run:/srv/606/tool=EACCES run:/bin/true=ok read:/srv/606/tool=ok create:/srv/606=ok"
row exec-hole "no-exec-paths = /srv; exec-paths = /srv/606" "run:/srv/606/tool=ok"
row tmpfs "temporary-filesystem = /srv:ro" "exists:/srv/606=ENOENT create:/srv=EROFS"
row tmpfs-bind "temporary-filesystem = /srv:ro; bind-read-only-paths = /srv/606" "read:/srv/606/file=ok
    create:/srv/606=EROFS create:/srv=EROFS"
row private-tmp "private-tmp = yes" "create:/tmp=ok list:/tmp=0 list:/var/tmp=0"

# --- devices
row devices "private-devices = yes" "exists:/dev/kmsg=ENOENT write:/dev/null=ok read:/dev/urandom=ok create:/dev/shm=ok
    mknod-block:/srv/606/blk=EPERM iopl=EPERM cap:CapBnd,27=0 cap:CapBnd,17=0 cap:CapEff,27=0"
row devices-user "private-devices = yes; run-as = nobody; capabilities = cap_net_raw" "cap:CapEff,27=0
    cap:CapBnd,27=0 cap:CapEff,13=1 mknod-block:/srv/606/blk=EPERM"
if [ -f /sys/fs/cgroup/cgroup.controllers ] && [ -z "$SANDBOX_PROBE" ]; then
    # private-devices is a /dev; the filter also holds for a node reached
    # in another file system.
    row devices-closed "private-devices = yes; device-policy = closed; slice = t606.slice" "read-pid1root:/dev/kmsg=EPERM
        devtmpfs:/mnt,kmsg=EPERM write:/dev/null=ok"
    row devices-bind "private-devices = yes; bind-paths = /dev/kmsg; device-policy = strict; device-allow = /dev/null rw; slice = t606.slice" "read:/dev/kmsg=EPERM
        write:/dev/null=ok read:/dev/zero=EPERM"
fi

# --- the kernel's settings
row tunables "protect-kernel-tunables = yes" "write:/proc/sys/kernel/panic=EROFS write:/proc/sysrq-trigger=EROFS
    write:/sys/module/printk/parameters/time=EROFS iopl=EPERM swapoff=EPERM read:/proc/sys/kernel/panic=ok write:/proc/self/comm=ok
    i386-getpid=SIGSYS|ENOSYS x32-getpid=SIGSYS"
# The /proc and /sys that namespaces of its own bring are protected too.
row tunables-ns "protect-kernel-tunables = yes; namespace-net = yes; private-pids = yes" "write:/proc/sys/kernel/panic=EROFS
    write:/proc/sysrq-trigger=EROFS write:/sys/module/printk/parameters/time=EROFS pid=1 ifaces=lo"
row modules "protect-kernel-modules = yes" "delete-module=EPERM init-module=EPERM finit-module=EPERM cap:CapBnd,16=0
    cap:CapEff,16=0 i386-getpid=SIGSYS|ENOSYS"
row logs "protect-kernel-logs = yes" "syslog=EPERM cap:CapEff,34=0"
row clock "protect-clock = yes" "settimeofday=EPERM adjtimex=EPERM clock-adjtime=EPERM clock-settime=EPERM clock-gettime=ok
    cap:CapEff,25=0 cap:CapEff,35=0"
row hostname "protect-hostname = yes" "sethostname=EPERM setdomainname=EPERM write:/proc/sys/kernel/hostname=EROFS"
row cgroups "protect-control-groups = yes" "create:/sys/fs/cgroup=EROFS|EPERM|EACCES|ENOENT create:/srv/606=ok"
row proc "protect-proc = invisible; run-as = nobody" "see:1=ENOENT see:self=ok"
row proc-noaccess "protect-proc = noaccess; run-as = nobody" "see:1=ok read:/proc/1/status=EPERM see:self=ok"
row proc-subset "proc-subset = pid" "exists:/proc/sys=ENOENT exists:/proc/meminfo=ENOENT see:self=ok"

# --- namespaces and mounts
row namespaces "restrict-namespaces = yes" "unshare:uts=EPERM unshare:user=EPERM unshare:mnt=EPERM unshare:net=EPERM
    unshare:cgroup=EPERM unshare:pid=EPERM unshare:ipc=EPERM clone:uts=EPERM clone:user=EPERM clone3:uts=ENOSYS
    setns:uts=EPERM fsopen=EPERM open-tree-clone:/srv=EPERM clone:none=ok run:/bin/true=ok"
row namespaces-uts "restrict-namespaces = uts" "unshare:uts=ok clone:uts=ok unshare:mnt=EPERM clone:mnt=EPERM setns:uts=EPERM
    clone3:uts=ENOSYS"
row namespaces-users "restrict-namespaces = yes; private-users = self" "unshare:user=EPERM unshare:mnt=EPERM"
row mounts "restrict-file-systems = yes" "mount:/mnt=EPERM umount:/proc=EPERM fsopen=EPERM open-tree-clone:/srv=EPERM
    mount-setattr:/srv=EPERM create:/srv/606=ok"

# --- system calls
row realtime "restrict-realtime = yes" "sched:1=EPERM sched:2=EPERM sched:1073741825=EPERM sched-setattr=EPERM sched:0=ok
    sched:3=ok sched:5=ok"
row suid "restrict-suidsgid = yes" "chmod-suid:/srv/606=EPERM fchmodat2-suid:/srv/606=EPERM open-suid:/srv/606=EPERM
    openat2-suid:/srv/606=ENOSYS mkdir-sgid:/srv/606=EPERM mknod-suid:/srv/606=EPERM chmod:/srv/606=ok create:/srv/606=ok"
row families "restrict-address-families = AF_UNIX AF_INET" "socket:1=ok socket:2=ok socket:10=EAFNOSUPPORT
    socket:16=EAFNOSUPPORT socket:17=EAFNOSUPPORT socketpair=ok i386-socket:16=SIGSYS|ENOSYS i386-socketcall:16=SIGSYS|ENOSYS
    x32-socket:16=SIGSYS"
row families-none "restrict-address-families =" "socket:1=EAFNOSUPPORT socket:2=EAFNOSUPPORT socketpair=ok"
row personality "lock-personality = yes" "personality:8=EPERM personality:0=ok personality-query=ok i386-personality:8=SIGSYS|ENOSYS"
row wx "memory-deny-write-execute = yes" "mmap-wx=EACCES mprotect-x=EACCES pkey-mprotect-x=EACCES|ENOSYS shm-exec=EPERM mmap-rw=ok"
row filter-deny "system-call-filter = ~@mount sethostname; system-call-error-number = EPERM" "mount:/mnt=EPERM fsopen=EPERM
    sethostname=EPERM create:/srv/606=ok i386-getpid=SIGSYS|ENOSYS x32-getpid=SIGSYS"
row filter-allow "system-call-filter = @system-service; system-call-error-number = EPERM" "mount:/mnt=EPERM
    sethostname=EPERM unshare:uts=ok swapoff=EPERM socket:2=ok create:/srv/606=ok"
row filter-arch "system-call-architectures = native" "i386-getpid=SIGSYS|ENOSYS x32-getpid=SIGSYS|ENOSYS sethostname=ok"

# --- credentials
row bounding "capability-bounding-set = cap_net_raw" "cap:CapEff,21=0 cap:CapEff,13=1 cap:CapBnd,21=0 sethostname=EPERM
    mount:/mnt=EPERM"
row bounding-user "capability-bounding-set = cap_net_raw; run-as = nobody; capabilities = cap_net_raw" "cap:CapEff,21=0
    cap:CapPrm,21=0 cap:CapEff,13=1 sethostname=EPERM"
# One asked for that a setting takes out of the bounding set: the service
# starts without it, and with the others.
row outside-bounding "capability-bounding-set = cap_net_raw; run-as = nobody; capabilities = cap_net_raw,cap_sys_admin" "cap:CapEff,21=0
    cap:CapPrm,21=0 cap:CapAmb,21=0 cap:CapEff,13=1"
row outside-clock "protect-clock = yes; run-as = nobody; capabilities = cap_net_raw,cap_sys_time" "cap:CapEff,25=0
    cap:CapPrm,25=0 cap:CapAmb,25=0 cap:CapEff,13=1"
row outside-devices "private-devices = yes; run-as = nobody; capabilities = cap_net_raw,cap_mknod" "cap:CapEff,27=0
    cap:CapPrm,27=0 cap:CapAmb,27=0 cap:CapEff,13=1"
row nnp "options = no-new-privs" "status:NoNewPrivs=1 chmod-suid:/srv/606=ok"
row securebits "securebits = noroot no-setuid-fixup" "securebits=5"
row umask "umask = 0077" "status:Umask=0077"
row keyring "keyring-mode = private" "keyring=ok"
if [ -z "$SANDBOX_PROBE" ]; then
    # dynamic-user is the UID alone; what systemd's DynamicUser= implies
    # beside it is what the converter writes, the second row.
    row dynamic "dynamic-user = yes" "create:/usr=EACCES create:/srv/606=ok status:NoNewPrivs=0 status:CapEff=0000000000000000"
    row dynamic-unit "dynamic-user = yes; remove-ipc = yes; restrict-suidsgid = yes; options = no-new-privs; private-tmp = yes; protect-home = read-only; protect-system = strict" "create:/usr=EROFS
        create:/srv/606=EROFS create:/tmp=ok list:/tmp=0 chmod-suid:/tmp=EPERM status:NoNewPrivs=1
        status:CapEff=0000000000000000"
fi
row user "run-as = nobody" "status:CapEff=0000000000000000 create:/usr=EACCES fds=none"

# --- namespaces of its own
row net "namespace-net = yes" "ifaces=lo socket:2=ok"
row pids "private-pids = yes" "pid=1 see:1=ok"

# --- the other commands of a service. A stop-command and a reload-command
# get what the service's process gets, and with "+" none of it.
cat > "$_sd/606-cmds" <<SVC
type = process
command = /bin/sleep 1000
protect-system = strict
read-write-paths = /srv/606
restrict-namespaces = yes
protect-hostname = yes
capability-bounding-set = cap_net_raw
run-as = nobody
reload-command = $_probe -o /srv/606/cmds create:/usr unshare:uts sethostname status:CapBnd status:CapEff
stop-command = $_probe -o /srv/606/cmds create:/usr unshare:uts sethostname status:CapBnd status:CapEff status:NoNewPrivs
SVC
sed 's/^\(stop\|reload\)-command = /&+/; s|/srv/606/cmds |/srv/606/cmds-plus |' "$_sd/606-cmds" > "$_sd/606-cmds-plus"
for _c in cmds cmds-plus; do
    slinitctl --system start 606-$_c > "$_out/$_c.start" 2>&1
    slinitctl --system reload-signal 606-$_c > "$_out/$_c.reload" 2>&1
    slinitctl --system stop 606-$_c > "$_out/$_c.stop" 2>&1
    _i=0
    while [ $_i -lt 100 ] && [ "$(grep -cx done "/srv/606/$_c" 2>/dev/null)" != 2 ]; do
        sleep 0.1
        _i=$((_i + 1))
    done
done
assert_eq "$(grep -cx done /srv/606/cmds)" 2 "the reload- and the stop-command ran"
assert_eq "$(grep -cx 'unshare:uts=EPERM' /srv/606/cmds)" 2 "both have restrict-namespaces"
assert_eq "$(grep -cx 'sethostname=EPERM' /srv/606/cmds)" 2 "both have protect-hostname"
assert_eq "$(grep -cE 'create:/usr=(EROFS|EACCES)' /srv/606/cmds)" 2 "neither writes /usr"
assert_eq "$(grep -cx 'status:CapBnd=0000000000002000' /srv/606/cmds)" 2 "both have the bounding set"
assert_eq "$(grep -cx 'status:CapEff=0000000000000000' /srv/606/cmds)" 2 "both run as the service's user"
assert_eq "$(grep -cx 'unshare:uts=ok' /srv/606/cmds-plus)" 2 "with + neither has restrict-namespaces"
assert_eq "$(grep -cx 'status:CapBnd=0000000000002000' /srv/606/cmds-plus)" 0 "with + neither has the bounding set"

test_summary
