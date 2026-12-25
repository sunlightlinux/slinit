% SLINIT-NSPAWN 8 "2026-09-08" "slinit" "Sunlight Linux"

# NAME

slinit-nspawn - launch a slinit container in a new set of Linux namespaces

# SYNOPSIS

**slinit-nspawn** **--name** *NAME* **--boot** *ROOTFS* [*flags*] [**--** *INIT-ARGS*...]

# DESCRIPTION

**slinit-nspawn** launches *ROOTFS* as a slinit container. It:

1. Creates fresh **PID**, **mount**, **UTS**, **IPC** and **cgroup**
   (since 4.0.3) namespaces (optionally **network** too — see
   **--private-network**) for a child
   process, and registers *NAME* → *child-PID* in
   */run/slinit/machines/* so **slinit-machinectl**(8) sees it and
   **slinit-journalctl -M** *NAME* can reach its journal.
2. In the child: sets the hostname, **pivot_root**(2)s into *ROOTFS* so
   the container sees it as **/**, and mounts a fresh */proc*, a
   read-only */sys*, a new tmpfs on */dev*, a new *devpts* instance on
   */dev/pts*, and tmpfs on */dev/shm*, */run* and */tmp*. A mount that
   fails is reported and skipped, except */dev* and its device nodes.
   See **ISOLATION**.
3. **exec**(2)s */sbin/slinit* (or **--init=**\ *PATH*) as PID 1 inside
   the new PID namespace.
4. Stays in the foreground: SIGTERM and SIGINT are forwarded to the
   container's init, and SIGHUP, the terminal going away, is forwarded
   as SIGTERM (since 4.0.3; it killed **slinit-nspawn** and left the
   container running). One that comes before there is an init ends the
   launch, with status 128 plus the signal number, and in the init's
   first 5 seconds it waits until the init handles it: the kernel drops
   a signal the PID 1 of a namespace has no handler for (since 4.24.0).
   When the container exits **slinit-nspawn**
   removes the registry entry and exits with the container's status.
   If **slinit-nspawn** itself dies, the container's init is killed
   with it (since 4.0.3), as **systemd-nspawn**(1) does with
   **PR_SET_PDEATHSIG**: see **prctl**(2).

Contrast with **systemd-nspawn**(1): the design is deliberately
smaller. There is no D-Bus, no networkd/resolved bridge, no
image-format probing, no OS-tree integration. The container is a
plain rootfs directory that runs slinit as PID 1; the host's slinit
tracks it via the same machine registry it uses for any other
namespaced process.

Must be run as root (effective UID 0); this is checked before anything
is created.

# CONSOLE

Started in the foreground of a terminal, with that terminal on standard
input and output, **slinit-nspawn** gives the container a terminal of its
own (since 4.23.0), as **systemd-nspawn**(1) does: a pty in the container's
*/dev/pts*, which */dev/console* points at. The init leads a session of its
own, with the pty as its controlling terminal and its standard input, output
and error. **slinit-nspawn** copies between the pty and the terminal, whose
window size the pty follows. The terminal is in raw mode meanwhile, so that
Ctrl-C and the like go to the container, and is as before when
**slinit-nspawn** ends, however it ends: a second process, its guard, puts
the modes back if it is killed. Output the container wrote before it ended
is all copied first.

Ctrl-] pressed three times within one second kills the container.

Otherwise the init gets the standard input, output and error
**slinit-nspawn** was started with, as in **systemd-nspawn**(1)'s pipe mode:
**slinit-nspawn --boot** *DIR* **| cat** is a way to ask for that.
*/dev/console* is then the terminal on standard input, or */dev/null* when
that is none, and the container runs in a process group of its own, which is
the terminal's foreground one while it runs if **slinit-nspawn**'s was (since
4.0.3). Started in the background of a job-control shell, **slinit-nspawn**
leaves the terminal to the shell; an init there must not read it.

# ISOLATION

The rootfs is mounted **nodev** (since 4.0.3), recursively, so a device
node shipped in the image cannot be opened. It is not **nosuid**: the
container's setuid binaries work. **systemd-nspawn**(1) leaves the root
**dev** and closes devices with a device cgroup instead; **slinit-nspawn**
sets up no cgroup, so the mount flag stands in for it.

*/dev* is a fresh **nodev** tmpfs (since 4.0.3; it used to be the
image's own */dev*), as under **systemd-nspawn**(1). It holds only
*null*, *zero*, *full*, *random*, *urandom* and *tty*, bind-mounted
from the host; the */dev/fd*, */dev/stdin*, */dev/stdout* and
*/dev/stderr* links; */dev/ptmx* pointing at *pts/ptmx*; the mount
points for */dev/pts* and */dev/shm*; and */dev/console*, see
**CONSOLE**. There
is no */dev/kmsg* (nor under **systemd-nspawn**(1)); **slinit**(8)
skips its kernel log reader without it.

An init that mounts **devtmpfs** on */dev* replaces all of this with
the host's device nodes: **slinit**(8) does so when it runs as PID 1
outside container mode. Start it with **--devtmpfs-path=** (empty) or
**--container** inside **slinit-nspawn**.

*/proc/sys*, */proc/acpi*, */proc/apm*, */proc/asound*, */proc/bus*,
*/proc/fs*, */proc/irq* and */proc/scsi* are read-only, and
*/proc/kallsyms*, */proc/kcore*, */proc/keys*, */proc/sysrq-trigger* and
*/proc/timer_list* are covered with */dev/null* (since 4.0.3), as
**systemd-nspawn**(1) makes them read-only and inaccessible: a writable
*/proc/sys* let the container set host-wide tunables such as
*kernel.core_pattern*, which runs a program as host root. With
**--private-network**, */proc/sys/net* stays writable, since those
settings belong to the container's own network namespace. */sys* is
read-only.

The container's init runs with **systemd-nspawn**(1)'s default
capability set (since 4.0.3; it had every capability): CAP_AUDIT_CONTROL,
CAP_AUDIT_WRITE, CAP_CHOWN, CAP_DAC_OVERRIDE, CAP_DAC_READ_SEARCH,
CAP_FOWNER, CAP_FSETID, CAP_IPC_OWNER, CAP_KILL, CAP_LEASE,
CAP_LINUX_IMMUTABLE, CAP_MKNOD, CAP_NET_BIND_SERVICE, CAP_NET_BROADCAST,
CAP_NET_RAW, CAP_SETFCAP, CAP_SETGID, CAP_SETPCAP, CAP_SETUID,
CAP_SYS_ADMIN, CAP_SYS_BOOT, CAP_SYS_CHROOT, CAP_SYS_NICE,
CAP_SYS_PTRACE, CAP_SYS_RESOURCE and CAP_SYS_TTY_CONFIG. The others,
CAP_SYS_MODULE, CAP_SYS_RAWIO, CAP_SYS_TIME, CAP_NET_ADMIN,
CAP_MAC_ADMIN, CAP_IPC_LOCK and the rest, are dropped from the bounding
and inheritable sets, so nothing in the container can regain them.
With **--private-network** CAP_NET_ADMIN is kept as well, to configure
the container's own network stack. There is no flag to retain more.

A seccomp filter (since 4.0.3) refuses with EPERM the system calls
**systemd-nspawn**(1)'s filter leaves out: **kexec_load**(2) and
**kexec_file_load**, **open_by_handle_at**(2), **perf_event_open**(2),
**fanotify_init**(2), **quotactl**(2), **lookup_dcookie**, **nfsservctl**,
**modify_ldt**(2), the protection-key and swap calls, the obsolete
ones, and the clock, module, raw I/O, **mlock**(2), **acct**(2),
**syslog**(2) and **bpf**(2) calls nspawn allows only with a capability
the container does not keep. Everything else is allowed. The filter
knows only the native architecture: a system call made through another
one, such as by a 32-bit x86 binary, kills the process. On other
architectures than x86-64 the container runs without a filter and a
warning is printed. **no_new_privs** is not set, as under
**systemd-nspawn**(1): the container's setuid binaries must work.

In its own cgroup namespace (since 4.0.3), as under
**systemd-nspawn**(1), the container sees the cgroup **slinit-nspawn**
was started in as the root of the hierarchy, in */proc/self/cgroup* and
in a cgroup2 file system it mounts, rather than the host's hierarchy.
**slinit-nspawn** itself stays in that cgroup, so the kernel lets the
container hand no controller down: cgroup limits set inside do not apply.

The init starts with a new, empty session keyring (since 4.22.0), as under
**systemd-nspawn**(1), and not the one **slinit-nspawn** was started with:
see **session-keyring**(7).

The init starts with default signal dispositions and an empty signal mask
(since 4.22.0), whatever **slinit-nspawn** was started with: under
**nohup**(1) it ignored SIGHUP, and so did all it started.

It also starts with umask 022, and as user and group 0 with no
supplementary groups (since 4.23.0), as under **systemd-nspawn**(1), and
not with what **slinit-nspawn** was started with. In a user namespace that
does not allow **setgroups**(2) the groups stay.

*/proc* and */sys* are created before **pivot_root**(2), so that they
also mount when **slinit-nspawn** itself runs inside a user namespace.

There is no user namespace. Root in the container is root on the host,
holding CAP_SYS_ADMIN: it can remount the read-only and **nodev** file
systems above, unmount what covers */proc*, and mount a fresh */proc*.
These protections keep a well-behaved container, and processes in it
without CAP_SYS_ADMIN, away from the host; they do not contain a
hostile root, as they do not under **systemd-nspawn**(1) without
**-U**. Do not boot an untrusted image with **slinit-nspawn**: that
needs a user namespace, which it does not provide.

# FLAGS

**--name** *NAME*
:   Container name; used as the registry key under
    */run/slinit/machines/* and as the default UTS hostname. Required.

**--boot** *ROOTFS*
:   Path to the container's root filesystem — the directory that
    **pivot_root**(2) targets; it must be an existing directory. Must
    contain at least */sbin/slinit* (or whatever **--init** points at)
    plus the shared-library graph the init needs. Required. When the
    init cannot be executed, the error says whether the file or its
    ELF interpreter is missing.

**--init** *PATH*
:   Init binary to **exec**(2) as PID 1 inside the container.
    Defaults to */sbin/slinit*.

**--hostname** *NAME*
:   Container's UTS hostname. Defaults to **--name**.

**--private-network**
:   Add **CLONE_NEWNET** to the namespace set so the container gets
    a completely empty network stack (no interfaces except loopback,
    which the container's own userspace must bring up). Without this
    flag the container shares the host's network namespace.

**--machine-dir** *DIR*
:   Override the registry directory (default */run/slinit/machines/*).
    A failure to write the entry is reported but does not stop the
    container.

**--setenv** *NAME*[=*VALUE*], **-E** *NAME*[=*VALUE*]
:   Set *NAME* in the container's init's environment (since 4.0.3), as
    **systemd-nspawn**(1)'s **--setenv**. Without **=**, the value is
    *NAME*'s in **slinit-nspawn**'s own environment, or empty. Can be
    given more than once; a later one for the same *NAME* wins, and any
    one overrides the defaults listed in **ENVIRONMENT**. *NAME* is
    letters, digits and underscores, not starting with a digit.

**--** *INIT-ARGS*...
:   Everything after **--** is passed verbatim to the container's
    init as argv, after argv[0]. Use this to hand *slinit* its own
    flags (**-d** service dir override, **--services-dir=**, etc.).

**-h**, **\--help**
:   Show flag summary. **-help** is accepted too.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# ENVIRONMENT

The container's init starts with **systemd-nspawn**(1)'s environment
(since 4.0.3), not **slinit-nspawn**'s:

    PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
    container=slinit-nspawn
    TERM=...  COLORTERM=...  NO_COLOR=...
    HOME=/root  USER=root  LOGNAME=root

*TERM*, *COLORTERM* and *NO_COLOR* are passed on from **slinit-nspawn**'s
environment, where set, when standard input is a terminal and *TERM* is
set and not *dumb*; otherwise *TERM* is *dumb*. **--setenv** adds to the
list or overrides an entry. Nothing else reaches the container: before
4.0.3 the init inherited **slinit-nspawn**'s whole environment,
credentials and **ssh-agent**(1) socket included, and the internal
**_SLINIT_NSPAWN_**\* variables that carry the launch parameters into
the child, so an **slinit-nspawn** run inside the container took itself
for such a child and failed. Those variables are now removed before the
init is executed, and ones **slinit-nspawn** inherits are not passed on.
Unlike **systemd-nspawn**(1) there is no *container_uuid*,
*NOTIFY_SOCKET* or *LISTEN_FDS*.

**slinit**(8) recognises *container=systemd-nspawn* and the other
well-known values for its platform keywords, but not
*slinit-nspawn*; the container's own service files control what each
service actually sees at exec time via **env-file** and related
directives (see **slinit-service**(5)).

# EXIT STATUS

**slinit-nspawn** waits for the container. Once the container's init
has started, the exit status is the container's own: its init's exit
code, or 128 plus the signal number when the init was killed by a
signal (since 4.0.3; it was 255).

An init that ends with **reboot**(2) does not exit: the kernel ends the
container as if a signal had killed its init. A container that powered
off or halted gives **0** (since 4.23.0; it was 130), as under
**systemd-nspawn**(1), and one that asked for a reboot gives **129**:
**slinit-nspawn** does not start it again, but a supervisor can.

**1**
:   Setup error before or during the launch: bad or missing flags
    (**--name** and **--boot** are required), *ROOTFS* is not a
    directory, not running as root, the namespaces could not be
    created, or the child failed to set up the container or execute
    the init.

# FILES

*ROOTFS*/sbin/slinit
:   The default init binary inside the container. Override with
    **--init**.

*/run/slinit/machines/*\ *NAME*
:   Registry entry created on launch and removed when the container
    exits, unless a container started later under the same name has
    replaced it (since 4.22.0). If **slinit-nspawn** itself is killed with SIGKILL, the
    container dies with it but the entry stays: remove it with
    **slinit-machinectl unregister**.

# EXAMPLES

Launch a container from a prepared Alpine minirootfs (see the
*demo/alpine-nspawn/* walkthrough in the repo):

    slinit-nspawn --name alpine-demo --boot /var/lib/machines/alpine \
        --private-network

Launch a container that shares the host's network stack (bridge /
routed containers), naming it *worker-01*:

    slinit-nspawn --name worker-01 --boot /var/lib/machines/worker

Pass extra flags to the container's slinit:

    slinit-nspawn --name minimal --boot /tmp/tiny -- \
        --services-dir=/etc/slinit.d --banner=""

Stream the container's journal from the host:

    slinit-journalctl -M alpine-demo -f

# SEE ALSO

**slinit-machinectl**(8), **slinit-journalctl**(8),
**slinit**(8), **slinitctl**(8), **systemd-nspawn**(1)

The *demo/alpine-nspawn/* directory in the source tree walks
end-to-end from empty rootfs to running container.

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
