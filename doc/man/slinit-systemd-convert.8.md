% SLINIT-SYSTEMD-CONVERT 8 "2026-09-08" "slinit" "Sunlight Linux"

# NAME

slinit-systemd-convert - port a systemd .service unit to a slinit service file

# SYNOPSIS

**slinit-systemd-convert** [*flags*] *unit-file* [*unit-file* ...]

# DESCRIPTION

**slinit-systemd-convert** reads one or more systemd unit files
(**.service** only) and emits equivalent slinit service files.

Only **.service** units are converted. A service's own **.socket**,
**.timer** and **.path** units are read beside it and become settings
of the one slinit service (**socket-listen** and the other
**socket-** settings, **start-on-calendar** and its kin,
**start-on-path-\***; see below). Given on their own, and **mount**
and **target** units, they are not converted: a mount maps to
**slinit-mount**(8) and a target to a **type = internal** aggregate,
by hand.

The one exception (since 4.15.0) is a socket with **Accept=yes**, for
which systemd starts an instance of the template *foo@.service* per
connection. Given *foo@.service* or *foo.socket* (or both), when
*foo.socket* has **Accept=yes** and the template is in the unit
directories, beside the input or among the inputs, the pair is
converted to the service *foo*: the template's command with
**socket-accept** = *yes*, run once per connection by
**slinit-inetd**(8), on the socket's listeners, with **MaxConnections** and
**MaxConnectionsPerSource** as **socket-max-connections** and
**socket-max-connections-per-source**. This is the pair systemd runs for
*sshd.socket* and *sshd@.service* (**sshd -i**). systemd hands each
instance its connection as descriptor 3 (*LISTEN_FDS=1*), or, where
one of its standard streams is **socket**, on its standard streams
only, with no *LISTEN_FDS*. The pair gets **socket-accept-fds** =
*listen-fds*, and a **FileDescriptorName** becomes **socket-fdname**,
unless a stream is **socket**: then nothing is added, as slinit-inetd's
default is the standard streams; a **StandardOutput** or
**StandardError** of **socket** with another **StandardInput** is noted,
as the connection is the instance's standard input too (before, the
connection was always on the standard streams, and a template without
a **socket** stream, which reads it from descriptor 3, as systemd's
varlink services do, was warned about). When there is a *foo.service* (found where the
pair is looked for, and not masked) or one is converted in the same
run, it is the service *foo*, as in systemd and when **slinit**(8)
loads units, and is told that the socket is not read for it: with a warning
where the socket is enabled, with a note otherwise (since 4.24.0);
the socket and the template are then refused as they were before
4.15.0, with a note naming *foo.service*, and nothing is written over
*foo*. A template with no **Accept=yes** socket
is still refused (instantiate it first: copy or link it as
*foo@bar.service*, which is converted as the instance *bar* since 4.22.0;
the loader needs no conversion to start *foo@bar*, see **slinit**(8)).

The unit is read as systemd reads it: a line ending in an unescaped
backslash continues on the next, and a comment line (first non-blank
character **#** or **;**) is skipped even inside such a continuation,
so an option commented out of a continued **ExecStart** stays out.

The converter recognises the [Unit], [Service] and [Install] keys that
have a slinit counterpart, among them **Description**, **Type**
(**simple**/**exec** → **process**, **forking** → **bgprocess**,
**oneshot** → **scripted**), **ExecStart**, **ExecStop**,
**ExecStartPre**, **ExecStartPost**, **Restart**,
**RestartSec**, **User** / **Group** (merged into **run-as**),
**EnvironmentFile**, **WorkingDirectory**, **RootDirectory**,
**PIDFile**, **KillSignal**, **TimeoutSec** / **TimeoutStartSec** /
**TimeoutStopSec**, **Nice**, **OOMScoreAdjust**, **UMask**,
**LimitNOFILE** / **LimitCORE** / **LimitDATA** / **LimitAS**, the
service directories (**RuntimeDirectory** and its siblings),
**Slice**, **Delegate**, the **Condition\*** keys slinit has,
**NoNewPrivileges**, **PrivateTmp** (**disconnected** and
**connected** become **yes**), **ProtectSystem**,
**ProtectHome**, the **ProtectKernel\***, **ProtectClock** and
**ProtectControlGroups** family (**ProtectControlGroups**=*strict*
becomes **yes** and *private* is left out, each with a warning: slinit
mounts no cgroup file system of a cgroup namespace; a value of one of
these that is not a boolean systemd accepts is ignored with a warning,
as systemd ignores it, where it used to be written
as **no**; the same holds for **ProtectSystem**, **ProtectHome**,
**PrivateDevices**, **PrivateNetwork**, **NoNewPrivileges** and
**ProtectHostname**, whose enum names are matched as written while a
boolean may be spelt in any of systemd's ways), **SystemCallFilter** (several lines
merge as in systemd; when an allow-list is followed by a **~** line,
or the other way round, the groups are expanded into one list of
syscall names; a call taken away with an errno of its own,
*uname:EPERM*, keeps it since 4.25.0, where it refused the unit before),
**RestrictAddressFamilies** (a **~** deny-list becomes the allow-list
of every other family, by number), **RestrictNamespaces** (a list of
namespace types, or **~** and a list, is carried as such, its lines
merged as systemd merges them; before 4.15.0 it became **yes**, which
refuses them all, with a warning), **ProtectHostname** (**private** becomes **yes**, with a
warning) and, since 4.0.3,
**ReadOnlyPaths**, **ReadWritePaths**, **InaccessiblePaths**,
**BindReadOnlyPaths**, **TemporaryFileSystem**, **ProtectProc**,
**ProcSubset**, **PrivateNetwork** (→ **namespace-net**; its loopback
interface is brought up, as systemd does, since 4.15.0, and with
**PrivateMounts=no** it gets **namespace-mount = no**), **CapabilityBoundingSet** (with **~**; empty,
it is *none*, which drops every capability, since 4.15.0) and
**AmbientCapabilities** (→ **capabilities**). A path with the **-**
prefix keeps it, and is skipped if it does not exist when the service
starts, as in systemd (since 4.22.0; before, one that did not exist when
the unit was converted was left out for good). What these cannot express is left out with a
warning: a **+** path (relative to **RootDirectory**), a specifier such
as **%r**, a **norbind** bind and the **noexec** option of a temporary
file system. **DynamicUser=yes** becomes **dynamic-user** = *yes* with
the sandbox systemd forces on such a service: **remove-ipc**,
**restrict-suidsgid**, **no-new-privs**, **private-tmp**,
**protect-home** = *read-only* unless the unit sets it, and, since
4.15.0, **protect-system** = *strict*, which leaves the service's own
runtime, state, cache and logs directories writable (before, it was
left out with a warning).

Confinement slinit cannot express makes the conversion fail, and a unit
loaded directly fail to load, rather than run less confined than the
unit says: a **RestrictAddressFamilies=~** naming a
family the converter does not know. (Before 4.15.0 a
**CapabilityBoundingSet** that keeps no capability at all was refused
too; it is *capability-bounding-set = none* now.)

**Restart** keeps its meaning where slinit has it (**always** →
**yes**, **on-success** → **on-success**; **on-failure**,
**on-abnormal**, **on-abort** and **on-watchdog** → **on-failure**;
**on-watchdog** also puts every exit code and every named signal in
**normal-exit**, so that, as in systemd, only the watchdog firing
restarts the service, and, unlike systemd, **runtime-max-sec** and a
realtime signal;
**on-abnormal** and **on-abort** also put
every exit code, 1 to 255, in **normal-exit**, so that, as in systemd,
an exit code does not restart a service that had started while an
unclean signal does. A note says where they still differ: slinit takes
**SIGUSR1** and **SIGUSR2** for clean ends and **SIGPIPE** not, where
systemd does the opposite; it restarts no service after a start
timeout, which **on-abnormal** does in systemd; and after the watchdog
or **runtime-max-sec** it restarts under **on-abort** too. A
**Type=forking** daemon is not slinit's child, so how it ended is not
known: it is restarted after any end, an exit code included, and
gets no **normal-exit** line). In slinit **restart** is for a service
that had started: a start that fails, the first one or that of an
automatic restart, is not tried again (but for a restart that fails for
want of processes, memory or file descriptors), where systemd applies
**Restart** to it too. A note says so (since 4.24.0) for **Type=notify**,
**notify-reload**, **forking**, **exec** and **dbus**, whose start can
fail before the service is ready; a **Type=oneshot** gets a warning, as
its **Restart** has no effect at all. slinit runs one
command per service, so of several **ExecStart** lines (a oneshot) only
the last is kept, with a warning naming the ones dropped. Several
**ExecStartPre**, **ExecStartPost**, **ExecStop**, **ExecReload** or
**ExecStopPost** lines become one **pre-start-command**,
**post-start-command**, **stop-command**, **reload-command** or
**finish-command** running them in turn, as systemd does, each having
to succeed for the next to run unless it has the **-** prefix (before,
only the last **ExecStop** and the first **ExecReload** were kept);
lines that differ in **+**, or that name a variable the shell sets
itself (**$PPID**), cannot share one command, and only one is kept,
with a warning: the last **ExecStop**, as before, and the first of the
others. Folded **ExecStop** lines share one **stop-timeout**, where
systemd gives each its own **TimeoutStopSec**; that is noted.

An **Exec** line is split into words as systemd splits it: single and
double quotes group, **""** is an empty argument, the C escapes
(**\\t**, **\\n**, **\\x41**, **\\s** ...) are decoded, specifiers are
expanded in each word once it is unquoted (since 4.21.0 also **%j**, **%J**,
**%P**, **%I**, **%f**, **%h**,
**%s**, **%u**, **%U**, **%g**, **%G**, **%d**, **%D**, **%T** and **%V**;
those that differ from host to host or boot to boot, **%H**, **%l**,
**%q**, **%m**, **%b**, **%a** and the os-release ones, are expanded in a
unit slinit loads itself and left with a warning in a converted file),
and each word is written
back quoted so that slinit's parser yields the same argument. A lone
**;** separates commands and **\\;** is a literal **;** argument; each
command counts as one more line of its kind. A line of a
slinit file cannot hold a newline: a command with one in an argument
(**\\n** in a **printf** format, which systemd turns into a newline) is
run through **/bin/sh**, which makes it (since 4.22.0; before, such a
command was dropped with a warning, as one is still that also has an
**@**, or a variable the shell sets itself).
A line systemd refuses (unbalanced quotes after the path, an empty path) makes the
conversion fail, unless its command has the **-** prefix.

In the other directives a pair of quotes with nothing in it, as in
**SystemCallFilter=""**, is not an empty value, as in systemd: it takes back
no earlier line and is ignored with a warning (since 4.24.0). As the first
line of **SystemCallFilter** or **RestrictAddressFamilies** it makes an
allow-list with nothing of the unit's own in it. For **User**, **Group**,
**SupplementaryGroups**, **DynamicUser**, **RootDirectory** and
**WorkingDirectory** it refuses the unit. To empty a list, write nothing
after the **=**.

Specifiers (**%n**, **%N**, **%p**, **%t**, **%S** ...) are expanded,
as systemd expands them when it loads the unit, in the **Exec** lines,
the paths, the **Listen\*** values, and in
**Description**, each word of **Environment** and **LogExtraFields**,
**User**, **Group**, **SupplementaryGroups**, **RequiresMountsFor**
and **WantsMountsFor** (before, these kept them literally, and a
**\*MountsFor** path holding one was left out with a warning).

A **.mount**, **.automount** or **.swap** unit (since 4.25.0) becomes a
service with the unit's whole name, *srv-data.mount*, that runs
**slinit-mount**(8); see **slinit**(8). What systemd orders such a unit
after by itself, the services that mount */etc/fstab* and have the network
up, goes by other names on each system: a note says to add them.

The prefixes of an **Exec** command: **@** gives **command-argv0**
(main command only); an argv[0] that a **command-argv0** line cannot
carry as it is (empty, holding a control character such as a newline,
or starting or ending with a blank) is dropped with a warning, and the
program gets its path as argv[0]. **:** is kept exactly: every **$** is
doubled, in **command-argv0** too, so slinit expands no variable
either. **|** runs the rest as one
**/bin/sh -c** script (systemd uses the login shell of **User=**, and
**/bin/sh** when it has none; with **@**, argv[0] is **-/bin/sh**),
after substituting variables in each word as above. **-** on
**ExecStartPre**, and on the **ExecStart** of a **oneshot**, runs the
command through **/bin/sh -c '"$@" || :'**, so that its failure,
a missing program included, is ignored as in systemd; on **ExecStartPost**
and **ExecStop** a failure already fails nothing in slinit. **-** on the
**ExecStart** of a long-running service, and **+** and **!** wherever
their meaning is lost, are reported as warnings.

A **Type=forking** unit without **PIDFile** gets **guess-main-pid =
yes**, as **GuessMainPID** is on by default in systemd (since 4.22.0;
it was converted to a service that could not start). The process is
looked for in the service's own cgroup, so such a unit, and one with
**ExitType=cgroup**, gets **slice = system.slice** (*app.slice* for a
user unit) when it has no **Slice**. With
**GuessMainPID=no** and no **PIDFile** slinit does not start it, and a
warning says so.

slinit has start hooks for **type = process** only. The **ExecStartPre**
and **ExecStartPost** lines of a **Type=oneshot** or **Type=forking**
unit therefore run from the service's **command**, one **/bin/sh -c**
running them before and after the **ExecStart** line (every one of a
oneshot's) in systemd's order; a failing step without **-** fails the
start, as in systemd. Until then they were written as
**pre-start-command** and **post-start-command**, which slinit ignores
on a **scripted** or **bgprocess** service, and never ran. The steps
share the service's **start-timeout**, where systemd gives each its own
**TimeoutStartSec=**. With **SuccessExitStatus=** the shell judges every
step's exit status against the list, as systemd does for the hooks too:
a step ending with a listed status is followed by the next, and a
oneshot's command ends with the status of its last **ExecStart**. A
signal in the list is recognised by the status 128+*n* the shell gives a
process killed by it, which a program that exits with that very code
shares.

A hook step the command cannot run as the unit asks is dropped on its
own, with a warning naming the line, and the other steps run: **+** or
**!** in a unit with **User=**, **Group=**, **SupplementaryGroups=** or
**DynamicUser=** (the command runs as that user); **+** in a unit with
any setting that confines its process - the sandbox, namespaces,
capabilities, **NoNewPrivileges=**, system-call filters, an LSM context
(the command runs confined); a line using **$MAINPID**, which slinit does not
provide; a line naming a variable the shell sets itself (**$PWD**,
**$PPID**, **$IFS**, ...), whose value there is not the unit's. Where the unit sets no user and no sandbox,
**+** and **!** change nothing and the step runs. The warning for a
dropped **ExecStartPre** says that the service starts without that
setup step.

slinit runs **pre-start-command**, **post-start-command** and
**stop-command** with the service's **run-as** user, group and
**supplementary-groups**, as systemd runs **ExecStartPre**,
**ExecStartPost** and **ExecStop** with **User=** and **Group=**
(since 4.0.3; until 4.0.3 the two start hooks ran as root, and a unit
with **User=** and such a hook got a warning). **+** on those three
lines becomes slinit's own **+** prefix (see **slinit-service**(5)), so
the command runs as root: **ExecStartPre=+/bin/mkdir -p /run/foo**
becomes **pre-start-command = +/bin/mkdir -p /run/foo**. **!** (run as
root, inside the sandbox) on **ExecStartPre** and **ExecStartPost**
becomes **+** too, with a warning if the unit has a sandbox: root is
what is kept. **!** on **ExecStop**, and **+** and **!** on
**ExecStart**, stay warnings: slinit would drop the stop command's
sandbox, and its main **command** takes no prefix. A program whose own
path starts with **+** (systemd's **!+path**) cannot be written without
slinit reading that **+** as its prefix, and is dropped with a warning.
**PermissionsStartOnly=yes**, systemd's deprecated way of saying **+** on
every command but **ExecStart**, writes those commands with **+** as if
each had it: **ExecStartPre**, **ExecStartPost**, **ExecStop**,
**ExecStopPost**, **ExecReload** and **ExecCondition**, wherever they
stand in the unit or its drop-ins relative to it. Until then it was
reported as having no equivalent, and such a unit (lvm2-lvmpolld,
mariadb, multipathd) ran its pre-start commands as the unprivileged
user.

systemd confines **ExecStartPre**, **ExecStartPost** and
**ExecStopPost** as it does **ExecStart**: a unit that confines the
service and has one of them without **+** gets **sandbox-hooks = yes**
(since 4.25.0; before, slinit's hooks ran outside the sandbox, and since
4.24.0 a warning said so). A warning is left for a line with **!**, which
runs outside the sandbox, and for the device, IP address, socket bind and
network interface filters, which do not reach a hook. With
**PrivateTmp=** or **PrivateNetwork=** a note says that each hook gets a
*/tmp* or network of its own, where in systemd the unit's commands share
one. The steps of a
**Type=oneshot** or *forking* unit run from its command, and are
confined.

**TimeoutStartSec** becomes **start-timeout** and **TimeoutStopSec**
**stop-timeout**; **TimeoutSec** sets both. **infinity** and **0** both
mean no timeout, as in systemd, and are written as **0**. A value that
is no time span (**garbage**, **-1**, an empty one) is ignored with a
warning, as systemd ignores it, and the timeout keeps its earlier value
or default. A
**Type=oneshot** unit that sets neither **TimeoutStartSec** nor
**TimeoutSec** (to a valid span) gets **start-timeout = 0**: systemd
gives a oneshot no start timeout by default, where slinit's default is
60 seconds. A unit with an **ExecStartPre**, **ExecStartPost** or
**ExecStopPost** that becomes a hook gets a **hook-timeout** (since
4.24.0): the start timeout for the first two, the stop timeout for the
last, the longer of them when it has both, and 90 seconds for one that is
not set. Several lines of one kind share that time, where systemd gives each
its own.

systemd substitutes a variable in an **Exec** line in two places only:
a word that is **$VAR** and nothing else (its value split into words,
none if it is empty or unset), and **${VAR}** anywhere in a word (its
value as one argument); **$$** is a **$**. Every other **$** is text to
systemd: **$VAR** inside a word, such as the **$HOME** of
**sh -c 'echo $HOME'**, **$1**, **$@**, **${VAR:-default}**, an
unclosed **${**. slinit expands every **$** when the service file is
loaded, so those are written **$$** and reach the command as systemd
passes them on; the path of the command is never expanded, as in
systemd. A word that is **$** followed by no valid name (**$1**,
**$HOME/x**) is dropped, and a **${...}** with no valid name inside
becomes empty, as systemd does at run time, with a warning. A command
with variables systemd substitutes is run through
**/bin/sh -c "exec ..."** (since 4.1.0), so that they are expanded
when it runs, from the service's environment (its **environment**
setting, from **Environment**, and its **env-file**), with the same
rules: **$VAR** split into words, **${VAR}** one argument; **exec**
keeps the program the service's process. Before, slinit expanded them
when the file was loaded, from its own environment, and one the
env-file set came out empty. The same holds for an
**ExecCondition**, which becomes an **exec-condition** shell command
with its variables written **$$** for that shell (before, they were
expanded at load, with a warning). Every
**EnvironmentFile** line becomes an **env-file** line (the first **=**, the
rest **+=**), read in order as systemd reads them, and the service gets
**env-file-format = systemd** (since 4.21.0), without which the quotes
in **OPTIONS="-x"** became part of the value; a file that cannot be
read is skipped whether or not it was marked **-**; the mark is kept (since
4.22.0), and a missing one so marked is not logged. slinit gives **$MAINPID** to the reload commands
only (a last **ExecReload** of the form **kill -HUP $MAINPID** becomes
**reload-signal**, which slinit sends after the **reload-command**;
any other is part of the **reload-command**, which reads it), not
to a **stop-command**: an **ExecStop** of
the form **kill** [**-s** *SIG*] **$MAINPID** becomes
**term-signal =** *SIG* when *SIG* is **TERM**, **INT**, **QUIT**,
**KILL** or the signal **KillSignal** names (a **HUP** or **USR1** sent
that way reloads the daemon rather than stopping it, and such an
**ExecStop** is dropped with a warning), and any other **ExecStop**
using it is dropped with a warning, leaving slinit to stop the service with its
term-signal. slinit sends the term-signal after the **stop-command**,
so such a line with other **ExecStop** lines after it is noted.

Dependencies: **Requires** and **BindsTo** become **depends-on**
(which stops this service when the dependency stops, as **BindsTo**
does); **Wants** becomes **waits-for**, or **wants** beside a
**Before** for the same service, which starts second then; a
**Requires** or **BindsTo** beside such a **Before** is **wants** and
**stop-propagated-from** (both since 4.21.0; the **Before** was dropped
earlier); **After** and **Before** become
**after** and **before**, ordering only, as in systemd (since 4.1.0;
through 4.0 **After** became **waits-for** and so also started the
other service, and **Before** was dropped; a loop they close is broken
when the units are loaded, see **slinit**(8)); **Requisite** becomes
**assert-service-started**. The service's own socket unit
(*foo.socket*, or those **Sockets=** names, or a socket unit of another
name that its **Requires=**, **BindsTo=** or **Wants=** names and whose
**Service=** is this service) is read beside it and
becomes **socket-listen** and the other **socket-** settings (one with an
**[Install]** section that nothing enables too, with a warning since
4.24.0), as when
**slinit**(8) loads the unit; the conversion notes say which listeners
and settings it left out, and a **SocketUser=**/**SocketGroup=** name
is written as the number it has on the converting host. Its timer
unit (*foo.timer*) and path unit (*foo.path*) are read beside it too,
and become **start-on-calendar** and **start-on-path-\***, as
**slinit**(8) describes. One of another name, whose **Unit=** or
**Service=** names this service (*nightly.timer* with
**Unit=foo.service**), is not read: a warning says that the service is
not started by it (since 4.21.0) and what to do if it should be; see
**slinit**(8). A **Requires**, **BindsTo** or **Wants**
without **After** waits for nothing in systemd. On a unit that is itself
**After** this one it becomes **wants** (since 4.24.0), with **part-of** for a
**Requires** and **stop-propagated-from** for a **BindsTo**, and a warning:
where slinit has a description of its own for the other service, and that does
not wait for this one, write **depends-on** (**waits-for** for a **Wants**)
instead; if that unit needs
this one as well, only the latter, with a warning. Unlike in systemd, a
restart of a unit in **BindsTo** then leaves this one stopped, unless that unit
**Requires** this one, and it stays up when that unit fails to start. Where the
services this one names lead back to it, **slinit** would refuse the files,
though it loads the units: since 4.24.0 such a **Wants** becomes **wants**,
and a **Before**, or else an **After**, that would close the loop is left out
with a warning; of two units after each other, the last by name keeps its
order. The units are read from the unit directories for that. Only
**.service** and **.socket** references become
dependencies, a socket as the service it activates
(**Requires=dm-event.socket** is **depends-on: dm-event**); a unit's
reference to itself, such as its own socket, is dropped with a note. A
socket unit that has no service of its name is one of another service's,
or one more of this service: **After**, **Before** and **Wants** on it are
dropped with a note, or with a warning where the socket belongs to the
service of its own name, or to one that is not there: slinit may have a
description of its own
(since 4.24.0), and **Requires** and **BindsTo** name
the service its **Service=** does. A **.mount**, **.automount** or **.swap** unit
that loads is named by its whole name in **After**, **Before**, **Requires**,
**BindsTo**, **Wants** and **PartOf** (since 4.25.0). One of a package,
outside */etc* and */run*, is not started for the service: it becomes
**after:** and a note, as for **RequiresMountsFor** below. A mount there is no
unit of (one of */etc/fstab* alone, **-.mount**), and a reference to a
**.target**, **.device**, **.slice**, **.path**, **.timer** or any other unit
type, is dropped with a note, since slinit has no such services (and
**sysroot.mount** is no **sysroot** service). A note names the services that a target in **Wants**,
**Requires** or **BindsTo** would start (since 4.24.0), such as the host key
services of sshd's **sshd-keygen.target**: slinit does not start them. It gives
the number where there are more than five, and is printed once in a run that
converts several units which pull the same target in. slinit fails to load a service whose
dependency of any kind does not exist, so each name written must exist
as a slinit service (or a unit slinit can load) on the target system.
A unit loaded directly is more forgiving, as systemd is: see
**slinit**(8). **PartOf** becomes **part-of**, **Conflicts**
**conflicts**, **OnFailure** **on-failure** and **Upholds**
**upholds** (a target in any of them is dropped;
**OnFailure=emergency.target** is a **failure-action**'s job), and,
since 4.7.0, **OnSuccess** **on-success**, **PropagatesReloadTo** and
**ReloadPropagatedFrom** **propagates-reload-to** and
**reload-propagated-from**, **PropagatesStopTo** and
**StopPropagatedFrom** **propagates-stop-to** and
**stop-propagated-from**. **JoinsNamespaceOf** has no slinit
equivalent and is reported with what to use instead;
**RequiresMountsFor** becomes **assert-mounts-for** and
**WantsMountsFor** (since 4.14.0) **wants-mounts-for**, which warns at
the start about a missing mount and starts the service anyway; the
**.mount** units in */etc* and */run* on the way to the path become
**depends-on:** and **waits-for:** (since 4.25.0), and one of a package only
**after:** and a note;
**WantedBy** / **RequiredBy** produce a note suggesting **slinitctl
enable**. **Alias** is not written as a second name: as in systemd it
takes effect where its symlink exists, which **slinit**(8) follows
when it loads units (since 4.14.0); a dependency on the unit's own
alias is dropped with a note.

**PassEnvironment** becomes **inherit-environment** (since 4.14.0;
before, it was reported and dropped): the names of slinit's own
environment the service inherits, while its **Environment** and
**EnvironmentFile** variables are passed whatever it says, as in
systemd; after an empty assignment it inherits none of slinit's
variables but *PATH*. With **-user** it is left
out with a note, since systemd's user manager passes its whole
environment. **PermissionsStartOnly** is described above, the
**ManagedOOM\*** keys below.

Of the socket unit, since 4.14.0, **FileDescriptorName** (or the
unit's own name) becomes **socket-fdname**, **Symlinks**
**socket-symlinks**, **PassCredentials**, **PassSecurity**,
**PassPacketInfo**, **KeepAlive**, **ReceiveBuffer**, **SendBuffer**
and **Backlog** the matching **socket-\*** options (since 4.25.0 also
**FreeBind**, **Transparent**, **Broadcast**, **NoDelay**, **PassPIDFD**,
**AcceptFileDescriptors**, **KeepAliveTimeSec**, **KeepAliveIntervalSec**,
**KeepAliveProbes**, **DeferAcceptSec**, **IPTOS**, **IPTTL**, **Mark**,
**TCPCongestion**, **PipeSize** and **BindToDevice**), **MaxConnections**
and **MaxConnectionsPerSource** (with **Accept=yes**)
**socket-max-connections** and **socket-max-connections-per-source**,
and an **ExecStartPost=systemctl \--user set-environment** *VAR*=*VALUE*
(**dbus.socket**'s) **socket-set-environment**. Since 4.24.0 its other
**ExecStartPost** and its **ExecStopPost** commands become a
**socket-post-start-command** and a **socket-post-stop-command**, and
**ExecStartPre** ones a **socket-pre-start-command** when each has a **-**.
Without it a failure keeps systemd from opening the socket; slinit has always
started such a service, so the command is left out, and a warning gives the
setting that runs it. All of them are left out, with a warning, from a socket
unit that sets a user, a sandbox or a packet filter (**IPAddressDeny**) for
them, and **ExecStopPre** always is. Its **Condition\*** and **Assert\***
lines and what it **Requires**, **BindsTo** or **Requisite** decide in systemd
whether the sockets are opened at all; slinit opens them whenever the service
starts, and since 4.25.0 a warning names each of these lines that the
service's own unit does not have as well (a note for **Wants**). Variables in them are taken from
slinit's own environment, not the service's.
Specifiers in
**Listen\*** values are expanded, and those made of a unit's name (**%n**,
and since 4.24.0 **%N**, **%p**, **%i** and the others) are about the socket
unit. A masked socket unit is left out, with a note (since 4.24.0).
Since 4.15.0 **ListenNetlink** becomes a *netlink:* **socket-listen**
and **ListenSpecial** a *special:* one, *special-rw:* when the unit
has **Writable=yes**. The paths of **ListenSpecial** and
**ListenFIFO** are simplified as systemd simplifies them (repeated and
trailing slashes, *.*), and one with a *..* component, which systemd
ignores, is left out with a warning. slinit has one set of socket
options per service, so an option one of a service's several socket
units sets applies to the listeners of the others too; a note says so
(since 4.15.0). An **OnFailure** of the socket unit is left out with a
warning (since 4.22.0): the socket is opened by the service's start.
Of the timer unit, **FixedRandomDelay**, **RandomizedOffsetSec**,
**OnClockChange** and **OnTimezoneChange** become
**start-on-calendar-fixed-random-delay**,
**start-on-calendar-randomized-offset**, **start-on-clock-change** and
**start-on-timezone-change** (since 4.14.0). Of the path unit,
**PathExists**, **PathChanged**, **PathModified** and
**DirectoryNotEmpty** become the matching **start-on-path-\***
directive, every path it names (since 4.14.0). The limits of the unit's
**Slice**, and of the slices above it, become **slice-setting** (since
4.25.0). **slinit**(8) describes
each in full, with what is reported instead of carried.

Since 4.1.0 every directive systemd defines for a **.service** unit
(the [Unit], [Service] and [Install] keys of its own parsing table) has
an answer, and a test checks it against that table. A directive is
either mapped onto its slinit counterpart, with its value translated
(**MemoryMax=512M** is **cgroup-memory-max = 536870912**,
**CPUQuota=50%** is **cgroup-cpu-max = 50000 100000**,
**RestartPreventExitStatus=TEMPFAIL** is **normal-exit = 75**,
**SuccessExitStatus=143** is **success-exit-status = 143** (since 4.15.0;
before, it was folded into **normal-exit**, with a note that the exit
still counted as a failure), the
**Condition\*** and **Assert\*** keys become slinit's **condition-\***
and **assert-\***, **ExecStopPost=** a **finish-command** (for a oneshot
and a forking service too since 4.21.0; a oneshot without
**RemainAfterExit=yes** gets a warning, since it stays started here and
runs it at its stop, not when its commands have ended),
**RemainAfterExit=yes** outside a oneshot is **remain-after-exit = yes**
(since 4.25.0; before, a note; there still is one, as slinit cannot tell
the crash of a *forking* unit's daemon from its clean end, and takes a
process that *SIGHUP*, *SIGINT*, *SIGTERM* or *SIGPIPE* ended for a
failed one unless **SuccessExitStatus=** lists them), and so on);
or reported with what to use instead, when slinit does without it
(**RestrictFileSystems=**, **PAMName=**, the disk-image
directives, among others); or skipped as meaningless outside systemd
(job modes, accounting switches that only feed systemd's own
reporting). A mapped value slinit cannot take is dropped with a
warning, as systemd drops an invalid assignment, except for a
directive that confines the service, where the unit is refused rather
than run less confined than it asks. Where slinit's setting behaves
differently from systemd's in a way that matters (**RuntimeMaxSec=**
does not mark the service failed, **KillMode=none** still ends in the
final kill, an **AppArmorProfile=** with **-** fails the start
where systemd would run unconfined), the mapping carries a note saying
so. A unit with resource-control directives (**MemoryMax=**,
**CPUWeight=**, **TasksMax=**, **IOWeight=** and the others that write
a cgroup value) and no **Slice=** gets **slice** = *system.slice*
(*app.slice* with **-user**), the slice systemd puts it in, with a note
(since 4.15.0; before, it got a warning and the values went to the
daemon's shared **\--cgroup-path**, or nowhere). Loaded directly, such
a unit's **Delegate=** on that added cgroup is best-effort: where the
cgroup file system is read-only it is warned about and the service
starts without it; in the converter's output the **slice** is written
into the file, and is then the service's own, as any **slice** is: with
**Delegate=** its start fails where the cgroup cannot be delegated, also
when the slice comes from **ExitType=cgroup** or **Type=forking** without
**PIDFile**, and a note says so (since 4.24.0).

A unit with **Delegate=** (*yes* or a list of controllers) and neither
**Slice=** nor a resource setting has, in slinit, no cgroup to delegate:
**delegate** acts on the service's own cgroup, which it has only with
**slice** or **cgroup**. Loaded directly, such a unit gets the same
**slice** = *system.slice*, best-effort in the same way. The converter's
output keeps **delegate** alone, with a note: a service file cannot say
best-effort, and a **slice** that cannot be made fails a delegating
service's start, which it would in a container whose cgroup tree is not
writable; add **slice = system.slice** to the file where it is. A
**slice** brought by a device, IP or socket-bind filter is that
filter's, never best-effort, with or without **Delegate=**. The **ManagedOOM\***
keys of systemd-oomd become slinit's **managed-oom-\*** (since 4.14.0),
which PID 1 acts on itself; a *kill* in a unit without **Slice=** (or
the resource settings that bring one) is
dropped with a warning, as the monitor needs a cgroup of the service's
own (see **slinit-service**(5), "Managed OOM kills"). **OOMRules=** has
no equivalent.

**PrivateUsers=** *yes*, *self* and *identity* become **private-users**
since 4.21.0; before, they were reported and left out. They still are
beside what slinit cannot set up in such a namespace (**ProtectProc=**,
**ProcSubset=**, **NetworkNamespacePath=**, **IPCNamespacePath=**,
**SmackProcessLabel=**, a **TemporaryFileSystem=** with a *uid=* or
*gid=* other than 0, **RootDirectory=** with its API file systems), and
so are *full* and *managed*.

Not carried over, and reported: the directives
listed in the notes of a conversion. (**Environment** becomes
**environment** and **PrivateDevices** **private-devices** since
4.1.0. The device filter systemd adds with **PrivateDevices=yes** comes
only with **DevicePolicy=** or **DeviceAllow=** in the unit; without
either, a warning says so, since 4.24.0. The same holds for the filter
systemd adds with **ProtectClock=yes**, since 4.25.0; with either in the
unit, **ProtectClock=yes** also adds **device-allow** = *char-rtc r*, as
systemd does, so that the service can read the clock.)

Warnings — something was dropped or will not behave as it did — are
always printed on stderr; notes about mappings that did happen, or
about references dropped as expected (such as **.target** units), are
printed only with **-verbose**.

Single-input mode writes to standard output. Batch mode
(**--output-dir**) writes one file per input into *DIR*, named
after the input basename with the *.service* (and any trailing *.in*)
suffix stripped.

# FLAGS

**-output-dir** *DIR*
:   Batch mode: write one slinit file per input into *DIR*, which is
    created if missing. Without this flag, output goes to stdout and
    only one unit may be passed at a time.
    A file already at an output name is replaced, so a rerun
    regenerates it; each file is written to a temporary name in *DIR*
    and renamed into place, so an interrupted run never leaves a
    partial file. A symbolic link at an output name is refused, never
    written through or replaced.
    A replaced file keeps its permission bits (and, run as root, its
    owner and group); a new one is created with mode 0644 less the
    umask. A hard link to the old file keeps the old content.

**-dry-run**
:   With **-output-dir**: print each file that would be written, on
    stderr, without touching the filesystem.

**-verbose**
:   Also print the per-service conversion notes to stderr — dropped
    target dependencies and manual follow-ups. Warnings are printed
    without it.

**-unit-dir** *DIR*
:   A directory to search for the unit's drop-ins (*NAME*.service.d/\*.conf,
    the dash-prefix and template forms, those of the unit's other names,
    which are symlinks to it there, and *service.d*), highest priority
    first; repeat it for several. Without it the unit's own directory is
    searched first, then */etc/systemd/system.control*,
    */run/systemd/system.control*, */etc/systemd/system*, */run/systemd/system*,
    */usr/local/lib/systemd/system*,
    */usr/lib/systemd/system* and */lib/systemd/system*, or with
    **-user** the user unit directories. Drop-ins apply on
    top of the unit as systemd applies them: a file in a higher-priority
    directory replaces one of the same name in a lower one, a symlink to
    */dev/null* masks it, and the files are read in the order of their
    names (since 4.1.0).

**-no-dropins**
:   Convert the unit file alone, ignoring its drop-ins.

**-user** (since 4.14.0)
:   Convert for the calling user's instance (**slinit -u**), as
    **systemd \--user** reads the unit: drop-ins and the service's
    socket, timer and path units are searched in the user unit
    directories (*~/.config/systemd/user* ... */usr/lib/systemd/user*,
    the order **slinit**(8) gives under *User instances*); **%t**,
    **%S**, **%C**, **%L**, **%E** are the caller's *$XDG_RUNTIME_DIR*,
    *$XDG_STATE_HOME*, *$XDG_CACHE_HOME*, *$XDG_STATE_HOME/log* and
    *$XDG_CONFIG_HOME*, and **%h**, **%s**, **%u**, **%U**, **%g**,
    **%G**, **%D** the caller's home, shell, name, UID, group, GID and
    *$XDG_DATA_HOME*; **User=** and **Group=** naming the caller are
    left out and another user refuses the unit, as does
    **DynamicUser=yes**; a unit without **WorkingDirectory=** runs
    in the home directory; and the **BusName=** of a **Type=dbus** unit,
    or of one without **Type=** (since 4.22.0), is waited for (**bus-name** in
    **slinit-service**(5)) on the session bus (**bus-name-scope** = *session*;
    before, on the system bus). The values are written into the output, so
    it is for the caller's own *~/.config/slinit.d*. Without **-user**,
    a unit from a *systemd/user* directory is converted for the system
    instance with a warning saying so.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

# EXAMPLES

Convert a single unit and inspect the result:

    slinit-systemd-convert /etc/systemd/system/nginx.service > \
        /etc/slinit.d/nginx

Bulk-convert every systemd unit that ships with a package into a
staging area for review:

    mkdir /tmp/staging
    slinit-systemd-convert --output-dir=/tmp/staging \
      --verbose /usr/lib/systemd/system/*.service

Convert a user unit for your own user instance:

    slinit-systemd-convert --user /usr/lib/systemd/user/pipewire.service \
        > ~/.config/slinit.d/pipewire

Preview a bulk conversion:

    slinit-systemd-convert --output-dir=/tmp/staging --dry-run \
      --verbose /usr/lib/systemd/system/*.service

# EXIT STATUS

**0**
:   All requested conversions completed.

**1**
:   No input, several inputs without **-output-dir**, the output
    directory could not be created, or one or more inputs could not be
    read, parsed or written — a non-**.service** unit, or a symbolic
    link at an output name, included.

**2**
:   Unknown flag.

# SEE ALSO

**slinit-service**(5), **slinit-openrc-convert**(8),
**slinit-runit-convert**(8), **slinit-check**(8),
**slinit-runner**(8), **systemd.service**(5)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
