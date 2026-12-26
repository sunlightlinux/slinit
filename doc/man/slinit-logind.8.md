% SLINIT-LOGIND 8 "2026-09-24" "slinit" "Sunlight Linux"

# NAME

slinit-logind - login, seat and session manager for slinit

# SYNOPSIS

**slinit-logind** [**--debug**]

**slinit-logind** **--user** [**--debug**]

**slinit-logind** **uaccess-device** *node* [*seat*]

# DESCRIPTION

**slinit-logind** implements *org.freedesktop.login1* on the system
bus: the interface desktop stacks use to find out who is logged in,
which session owns the screen, and whether the machine may be put to
sleep. It exists so a slinit system can run GDM, GNOME, XFCE and the
portals without elogind's daemon.

The interface belongs to another project, so upstream's definition is
the contract, not slinit's current behaviour — see **STABILITY.md**.
Where the two differ, the difference is the bug.

It is an ordinary slinit service (**type = process**), not part of
PID 1. Nothing in slinit's own operation depends on it; only the
desktop stack does.

## What it is not

**slinit-logind** is not a user service manager. It starts each user's
own one, slinit's *user-manager@*uid service (since 4.8.0), and answers
*org.freedesktop.systemd1* well enough for per-user auto-activation to
succeed, but it starts no units. That is deliberate: it also does not
create */run/systemd/system*, the beacon **sd_booted**(3) looks for, so
**gnome-session** takes its standalone path and spawns each required
component itself rather than waiting for a manager that would never
arrive.

It does not create sessions on its own either: a PAM module calls
*CreateSession* at login. On Sunlight that is **pam_slinit.so**, from
slpam; elogind's **pam_elogind.so** works too. slinit ships what else
the elogind package used to provide for it — the bus policy, the polkit
action and the udev rules under **FILES** — so that package is not
needed (since 4.3.0).

# OPTIONS

**--user**
:   Session-bus mode. Connects to the caller's *DBUS_SESSION_BUS*,
    registers only the *org.freedesktop.systemd1* compatibility stub,
    and blocks until the session bus goes away. A session bus is
    per-user and has no authority over hardware or power, so login1 and
    the */run/systemd* tree are skipped entirely. This is the mode a
    per-user auto-activation unit starts.

**--debug**
:   Log every D-Bus method dispatch to stderr. See **LOG LEVEL** for
    doing so in a daemon that is already running.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

**uaccess-device** *node* [*seat*] (since 4.3.0)
:   Give the active user of *seat* (default *seat0*) read and write on
    the device *node*, and take it from anyone else, then exit. Since
    4.11.0 the users of sessions whose *ExtraDeviceAccess* names one of
    the node's *xaccess-ID* tags get it too. It is the udev hotplug
    helper, run from *73-slinit-seat-late.rules*; see **DEVICE ACCESS**.
    Exits 1 on a name that is not a seat or not under */dev*.

# SESSION ACTIVITY

A session's *Active* property follows the foreground VT, which is how
elogind decides it. The daemon watches
*/sys/class/tty/tty0/active* — the kernel's record of the foreground
VT — and re-evaluates every session when it changes.

This matters more than it sounds. A greeter such as **gnome-shell**
fades its login dialog to fully transparent when it hands over to a
session, and brings it back only when it observes its own session's
*Active* go from false to true. A daemon that reports every session as
permanently active never produces that transition, and the greeter
comes back as a blank screen after logout.

Where there are no virtual terminals — a kernel without them, a
container — the daemon keeps count itself, as systemd and elogind do
(since 4.24.0): a session that opens on the seat becomes its active
one, *ActivateSession*, *SwitchToNext* and *SwitchToPrevious* bring
another to the front, and when the active one ends none is, until then.
A login on */dev/console* is on *seat0* too: it takes the front from a
desktop that runs there, and after its logout no session is active until
the desktop's is activated or another opens. A restarted daemon goes on
with the session that was in front; if none was, the newest session of
the seat becomes the active one. Before, every session of such a seat
was active at once.

## Idleness

Since 4.6.0 each session reports whether its user is idle, in the
*IdleHint*, *IdleSinceHint* and *IdleSinceHintMonotonic* properties, and
so do users, seats and the manager. Before, *SetIdleHint* was accepted
and dropped and every one of them read false.

- A graphical session (*x11*, *wayland*, *mir*) reports its own
  idleness: the desktop calls *SetIdleHint* when the user stops and
  starts touching the machine. It is not idle until it first says so.
  The call is refused with *org.freedesktop.DBus.Error.NotSupported* on
  any other session, as in systemd.
- A text session (type *tty*, or no type with a terminal and no
  display) is idle once its terminal has gone the shorter of
  **IdleActionSec** and **StopIdleSessionSec** without a keystroke, and
  never if both are 0/*infinity*, read from the terminal's access time
  as systemd-logind reads it: the terminal the session was opened on,
  which must be under */dev*, or else, for a session opened without one
  (an ssh login) or whose terminal cannot be read, its leader's
  controlling terminal. Its *IdleSinceHint*
  is that access time, idle or not. Until 4.15.0 the wait was a fixed
  five minutes and *IdleSinceHint* five minutes after the access time.
- Sessions of other types, and background and manager sessions, which
  nobody sits in front of, are never idle.
- A user or a seat is idle when all of its sessions that can be are,
  since the latest of them went idle, and otherwise not idle since the
  earliest of the others, as in systemd. The manager is too, also with
  no session at all, counted from when the daemon started — but never
  while a *block* lock on *idle* is held.

A graphical session's *IdleSinceHint* is when the hint last changed, so
repeating a hint does not move it. The properties are computed each time
they are read (since 4.15.0; before, a text session's were brought up to
date only by the **IdleAction** loop, and read false without one): one
*lstat*(2) per text session, plus a read of the leader's
*/proc/PID/stat* for one opened without a terminal. They emit
*PropertiesChanged* when a graphical session's hint moves; a terminal
going idle signals nothing, as in systemd.

## Changing a session after it opened

Since 4.6.0 a session can change what it is, by systemd's rules:
*SetType* (one of *unspecified*, *tty*, *x11*, *wayland*, *mir*, *web*),
*SetDisplay* (graphical sessions only) and *SetTTY* (which takes a
descriptor of the terminal, not its name, and refuses one whose name
means another file here, as a container's */dev/pts/3* does) are the session controller's —
the bus name that called *TakeControl*; anyone else is refused
*org.freedesktop.login1.NotInControl*, as in systemd (*AccessDenied*
before) — and *SetClass* only upgrades a *user-incomplete* session to
*user*, and only for the session's owner or root (root was refused
before, which systemd does not do). *SetClass("user")* on a session
already *user* succeeds with nothing to change; any other class, or a
session of another class, is *InvalidArgs*. *SetType* is refused
*NotSupported* to a background, manager or *none* session, as are
*SetIdleHint* (also to a lock screen), *SetLockedHint* (also to a
greeter or lock screen) and *TakeDevice*: the classes systemd gives no
type, idle hint, lock or devices to. Writing the *IdleHint* or
*LockedHint* property is the method by another name, with the same
checks (systemd has both read-only).
A change of type or class elects the user's *Display* again (since
4.22.0), the session that stands for the user: the *Display* property of
the user, *DISPLAY=* in */run/systemd/users/UID* and the *auto* session
of a caller outside any. A *user* session goes before a *user-early* one
and that before the light ones and a greeter, then a graphical one
before a text one, then the oldest; background, manager, lock screen and
*user-incomplete* sessions are never it. Before, the property named the
oldest session of any kind.
The usual case is a login on a text console that starts a Wayland
compositor: the compositor takes control and calls *SetType("wayland")*,
and from then on the session counts as graphical, for idleness among
other things. The record, the compat file under */run/systemd/sessions*
and the properties all follow.
When the controller releases control, or leaves the bus, the session
goes back to the type it had before the first *SetType*, as in systemd:
a console login whose compositor has exited is a *tty* session again,
idle by its terminal. It used to keep the compositor's type, and with
it the compositor's last idle hint.

## Brightness

*Session.SetBrightness(subsystem, name, brightness)* lets the user in
front of the screen set a backlight or LED without root (since 4.6.0);
GNOME's settings-daemon drives its brightness keys and slider through it.
*subsystem* is *backlight* or *leds*, *name* a device under
*/sys/class/SUBSYSTEM/*, and the value is capped at the device's
*max_brightness*. The caller must own the session, or be root, and the
session must be the foreground session of a local seat. That last part is
stricter than systemd, which counts a session without a seat as active
and so lets an ssh login dim the console. A device that udev puts on
another seat (*ID_SEAT*) is refused.

One value is written at a time (since 4.25.0). Of those that arrive
during a write only the newest is written after it, so a slider does not
queue up writes on a panel that is slow to change.

# DEVICE ACCESS

The user of a seat's active session gets read and write on that seat's
devices that udev tags **uaccess** — the GPU's card node, sound,
cameras, optical drives, game controllers — through a POSIX ACL, and
loses it when another session becomes active, as with systemd-logind
and elogind (since 4.0.1). The devices are the nodes listed under
*/run/udev/tags/uaccess* whose *ID_SEAT* is the seat (*seat0* when
unset). Root needs no entry and gets none; with nobody at the seat the
nodes are back to their mode bits.

The static nodes udev lists under */run/udev/static_node-tags/uaccess*
(*/dev/snd/seq* and */dev/snd/timer*), which are there before their module
is, so that opening one loads it, go to the user at *seat0* in the same
way (since 4.24.0).

A device plugged in later is handled by udev (since 4.3.0): slinit's
*73-slinit-seat-late.rules* runs **slinit-logind uaccess-device** for
it, which reads the seat's *ACTIVE_UID* from */run/systemd/seats* and
sets the one node's ACL the same way, as systemd's **uaccess** builtin
and elogind's helper do. Until the daemon has written that directory
the helper changes nothing. The tagging rules are slinit's own copies of
the device set systemd and elogind tag; multi-seat by hardware
(*ID_AUTOSEAT*) is left out, since only *seat0* is managed. Before
4.3.0 this was left to elogind's rules, so it needed the elogind
package.

Before, nothing granted this. Under X11 it does not show, since the X
server runs as root, but a Wayland compositor opens the card node
itself: Plasma's Wayland session fell back to the login screen unless
the user was put in the *video* group, which hands the card to that user
whoever is at the screen.

## What a seat can do

A seat's *CanTTY* and *CanGraphical* (on D-Bus, over Varlink, and as
*CAN_TTY=* and *CAN_GRAPHICAL=* in */run/systemd/seats/*, which
**sd_seat_can_tty**(3) and **sd_seat_can_graphical**(3) read) are worked
out as systemd-logind works them out. *CanTTY*: the seat is *seat0* and
the machine has virtual terminals (*/dev/tty0*). *CanGraphical*: a device
udev tagged **master-of-seat** is on the seat — a DRM card, or with
*nomodeset* a framebuffer (*71-slinit-seat.rules*, or elogind's
*71-seat.rules*) — read from */run/udev/tags/master-of-seat* and each
device's *ID_SEAT*. Without that index (no udev, or no rule tagging
**master-of-seat**) a DRM card or framebuffer under */sys/class* makes
*seat0* graphical.

A GPU udev probes after the daemon starts makes the seat graphical then:
a seat that is not yet is probed again when a uevent announces a card
(since 4.21.0), every second for the first
minute and every ten seconds after, and when it becomes graphical
*CanGraphical* changes with *PropertiesChanged* and the seat file is
rewritten, which is what SDDM and GDM wait for. Once true it stays true.
Both were always true before, so a display manager on a headless server
or a kernel without VTs was told it could start a greeter there.

## Extra device access

A session can also be given devices whether or not it is at the screen
(since 4.11.0), as with systemd-logind: its *ExtraDeviceAccess*, which
only a Varlink login carries (see **VARLINK INTERFACE**), lists IDs, and
its user gets read and write on every device udev tags *xaccess-ID* for
one of them, for as long as the session lasts — a headless test or
compute session given the GPU's render nodes, say. A device's named
users are then the union, as systemd's **uaccess** builtin computes it:
the seat's active user when the device is tagged **uaccess**, and the
user of every session asking for one of its *xaccess-* tags; a VT
switch moves the first and leaves the others. Only current tags count
(udev's *Q:* lines; *G:* on eudev, which writes no other), so a rule
that stops tagging a device stops granting it. Root needs no entry.

slinit's *70-slinit-uaccess.rules* tags the devices systemd gives IDs:
render nodes and AMD's *kfd* as *xaccess-render*, accelerators as
*xaccess-accel*, and anything with *ID_DEBUG_APPLIANCE* as
*xaccess-debug-appliance* (and **uaccess**, as systemd does). Render
and accelerator nodes are not tagged **uaccess**. systemd tags them at
all, **uaccess** and *xaccess-* both, only when built to keep them from
everyone (a restrictive group-render-mode); with its default mode 0666
they need no grant. Here they carry the *xaccess-* tag always, so the
grant works whatever mode udev gives them; on a node open to everyone it
changes nothing. An administrator's rule before *73-* may add other
*xaccess-* tags; it also sets *ENV{SLINIT_XACCESS}="1"*, so a device
that appears later reaches the helper. *73-slinit-seat-late.rules*
names each tag it acts on exactly: eudev compares *TAG==* as a plain
string, so a pattern there would match nothing.

The named-user entries on a tagged device are the daemon's: one an
administrator set by hand (with **setfacl**) is removed at the next
change, as systemd's builtin removes it. If an ACL cannot be written,
every named user is taken off that device rather than leaving a stale
grant.

The daemon writes the ACLs when a session with *ExtraDeviceAccess*
opens or closes, before *CreateSession* answers, for the nodes listed
under */run/udev/tags/xaccess-ID*. systemd instead triggers a udev
*change* event for them and lets its builtin recompute; doing it in the
daemon re-runs no other rule for the device and leaves no window in
which the new session lacks its devices. A device that appears later
goes through the hotplug helper, which reads the sessions'
*EXTRA_DEVICE_ACCESS=* from */run/systemd/sessions* and skips a session
in state *closing*, as systemd's builtin does.

The IDs come from the PAM module, from *XDG_SESSION_EXTRA_DEVICE_ACCESS*,
which a lax PAM stack lets the user being logged in set, exactly as in
systemd: *pam_env.so user_readenv=1*, or an sshd that accepts the
variable (**slpam-audit**(8) reports both). The grant does not depend on
the session's class or on its being local: a remote or background
session that names an ID holds those devices for as long as it lasts,
as in systemd. What they can reach is only what an administrator's udev
rules tag *xaccess-ID*; tag only devices any user who can log in may
have.

# SESSION CONTROL

A session's controller — the compositor that called *TakeControl* —
loses control when its connection leaves the bus, with every device it
was handed, so the next compositor can take the session (since 4.0.1).
Before, a compositor that died kept its session taken, and KWin, which
restarts itself, was refused *DeviceIsTaken* every time after. The
controller calling *TakeControl* again, forced or not, is answered
success and keeps its devices, as in systemd; it was refused
*DeviceIsTaken*, and a forced repeat closed its own devices under it.
Another caller, without *force*, is refused *System.Error.EBUSY*, as by
systemd and elogind (since 4.24.0; *DeviceIsTaken* before).

*TakeDevice* hands out only what systemd-logind does: character devices
of the *drm* subsystem named *card\**, *input* named *event\** and
*hidraw*, and only to a session with a seat (since 4.0.3). Any other
device is refused with *System.Error.ENODEV* (*NoSuchDevice* before
4.15.0), and a seatless session with *AccessDenied*, as is a session
on another seat than the device's (udev's *ID_SEAT*, *seat0* when
unset). Before, any character or block device resolved, so a
session's owner could be handed */dev/mem* or a disk open read/write.
A device the session already holds is refused with *DeviceIsTaken*, as
systemd refuses it: *ReleaseDevice* is not counted, so a caller that
wants a second descriptor duplicates its own (since 4.15.0; before, a
duplicate of the held one was handed out).

While a session on a VT has a controller, the daemon holds that VT for
it, as systemd-logind does (since 4.0.2): *VT_PROCESS* mode, graphics
mode, and the console keyboard off, so keystrokes reach only the
compositor. When the kernel asks to switch away, the session's devices
are paused — DRM master dropped, input devices revoked — and the
controller is told with *PauseDevice* before the switch is let through;
when the session's VT comes back to the front they are resumed, a
revoked input device reopened, and the controller sent *ResumeDevice*
with the descriptor. Both signals go to the controller alone, never
broadcast. A device taken while the session is in the background comes
back paused, with *inactive* set. The VT is given back, in text mode
with automatic switching, when control is released. It goes back to
root, or, when it is the terminal of the session's own text login and
the login goes on, to its user (since 4.21.0; before, root had it, and
tmux or a pinentry started from that shell could not open its
terminal). One that belongs to somebody else by then is left to them. Before 4.0.2, a VT
switch away from a Wayland session — a display manager's "Switch User"
— could wait for good, and the session kept DRM master behind it.

A device that leaves its session is stopped first, as in systemd: a DRM
node loses master and an input or hidraw node is revoked, so the copy
of the descriptor the controller keeps reads nothing more. That holds
for *ReleaseDevice*, *ReleaseControl*, a controller that leaves the bus
or is displaced by a forced *TakeControl*, and the end of the session.
On *ReleaseDevice*, and for each device a displaced controller held,
the controller is sent *PauseDevice* with the type *gone*.
*ReleaseDevice* and *PauseDeviceComplete* for a device the session does
not hold are refused *DeviceNotTaken*, as in systemd (since 4.22.0;
before, they succeeded).

A device unplugged while a session holds it leaves the session at once,
and its controller is sent *gone* for it (since 4.21.0; before, it went
unnoticed, and the same device plugged back in, which gets the same
minor, was refused *DeviceIsTaken* unless the compositor had released it
first). The daemon follows the kernel's uevents for this
(*NETLINK_KOBJECT_UEVENT*, its own group and udevd's). An event only
says when to look: a device is gone when */sys/dev/char* says so, and
when events were lost every held device is looked at. Where there is no
netlink, as in some containers, or where the daemon's service forbids
*AF_NETLINK*, it goes on without: an absent device is then noticed when
the session takes it again or is resumed.

Revoking a hidraw node takes a kernel that has *HIDIOCREVOKE*, which
is much younger than the input one (*EVIOCREVOKE*). On a kernel
without it the node stays usable by whoever held it, through a VT
switch and after it is released; the daemon says so once in its log
the first time it happens.

A controller keeps its control across a restart of the daemon (since
4.21.0): the session's record names it, and the new daemon gives control
back, with the VT, when the same process still has that name on the bus.
The compositor can go on taking devices, a keyboard plugged in later
among them, and need not call *TakeControl* again; if it does, the
answer is success. It takes a kernel with pidfs (6.9) to recognise the
process; on an older one, and before 4.21.0, the session has no
controller until its compositor calls *TakeControl* again. A controller
that went away while no daemon ran gives the session its type back, as
when it leaves the bus, and its VT, if it is still as the daemon before
left it, goes back to text mode. The daemon takes its bus name once the
controllers are back, or after 3 seconds if the bus daemon is slow to
say who they are; one that could not be asked about, twice, has to call
*TakeControl* again. A session whose control was taken under a daemon
older than 4.21.0 names no controller: the upgrade to 4.21.0 itself is
like any restart before it, and only later ones are helped.

The VT is set up again only if nobody answers for it: its mode is the
one the daemon before set, or the kernel has put it back to automatic
since. A controller that has set its own, as an X server does to answer
the release signal itself, keeps it.

The devices already handed out are kept over a restart when the
daemon's service has a descriptor store (since 4.22.0). Its service
description needs

    file-descriptor-store-max = 256

(*FileDescriptorStoreMax=* under systemd), which is also the most
devices the daemon keeps there. The service manager then holds a copy of
each descriptor and passes it to the next daemon, which goes on pausing
and revoking the device as before. A VT switch that happened while no
daemon ran is made up for: the devices of a session in the background
are paused, those of one that came to the front resumed, and the
controller is told, as it is of a device unplugged meanwhile. A device
goes back only to the session and the controller that held it, once that
controller has its control back, and only if the descriptor is that
device. Any other is stopped and closed: that of a session that ended or
of a controller that left while no daemon ran, and that of a controller
the bus daemon does not answer for, asked a third time for up to 10
seconds. That compositor has to be started again. A device that leaves
its session leaves the store. The store belongs to the service: it
survives a crash and **slinitctl restart**, not **slinitctl stop**, nor a
restart limit that was reached.

Without a store, under a service manager that has none, or before 4.22.0,
they are not kept: after a restart the
compositor's descriptors of them still work, but they are neither paused
on a VT switch nor revoked when their session lets go of them or ends.
An X server stops using its own when it answers the release signal, and
then waits for *ResumeDevice* to come back, which a daemon that holds
no devices of it never sends: an X session that is switched away from
after a restart stays blank, as with any earlier version. A Wayland compositor is not told to, and one sent to the background goes
on reading the keyboards it held, as after a restart of any earlier
version; those it takes after the restart are paused and revoked as
usual. Logging out and in after a restart of the daemon sets both right.

# SESSION LIFETIME

A session ends when its leader process exits, which the daemon watches
through a pidfd, or on an explicit *ReleaseSession*. This is how
systemd-logind has worked since v258. *CreateSessionWithPIDFD* names the
leader by a pidfd instead of a pid, so a pid reused between the caller
reading it and the daemon acting on it cannot make another process the
leader.

Session records live in */run* and outlast the daemon. A restarted
slinit-logind ends every session whose leader is gone and watches the
rest. Since 4.11.0 the leader is the process the record names, not just
its pid: the record keeps the leader's pidfd inode (*LeaderPIDFDId*,
on Linux 6.9 and later), and a session whose leader exited while no daemon ran, its pid since
taken by another process, is ended too. Before, it stayed open,
watching the other process. The scopes of sessions that no longer exist
are removed at the start, or once they empty. A session that was being
terminated (below) when the daemon ended is terminated by the next, with
the whole five seconds (since 4.25.0).

*TerminateSession*, *TerminateUser*, *TerminateSeat* and the user and
seat objects' *Terminate* end the session's processes as well as the
session, as systemd-logind stops the session's scope (since 4.0.3): every
process in the session's cgroup is sent SIGTERM, SIGCONT and SIGHUP, and
whatever is left five seconds later is SIGKILLed through the cgroup's
*cgroup.kill*. Nothing outside the session's cgroup is signalled. Before,
only the records were dropped and the processes kept running, untracked.

*CreateSession* refuses with *org.freedesktop.login1.SessionBusy*, as
systemd-logind does, when the leader already leads or runs inside a
session (**su**(1) or **sudo**(8) from a session; **pam_slinit**(8) takes
that as nothing to open), and when a session other than a greeter
already holds the requested VT on *seat0*; one whose leader has exited does
not hold it and is ended first (since 4.23.0). Being active follows the
foreground VT, so either would let a second session count as active and
local on somebody else's console. A greeter may share a VT either way
round, which is how a display manager hands its VT to the user session.

A leader that has exited by then, named by a pid or a pidfd, is refused
with *org.freedesktop.DBus.Error.UnixProcessIdUnknown* (since 4.23.0). Only the
leader is moved into the session's cgroup, never the process that started
it.

It refuses with *org.freedesktop.DBus.Error.InvalidArgs*, as
systemd-logind does (since 4.9.0): a uid of -1; a leader of pid 1; a
type other than *unspecified*, *tty*, *x11*, *wayland*, *mir* or *web*;
a class systemd does not know, or *none*; a desktop with a control
character, a quote or a backslash in it, or not UTF-8; a VT number
outside 1-63 on *seat0* when the machine has VTs, or any VT number on a
seat without them. A seat it has not registered is
*org.freedesktop.login1.NoSuchSeat*. An empty type or class is still
accepted. PAM modules take most of these from *XDG_\** variables, which
a stack that reads the user's own files can let the user set; each
string the daemon then writes into */run/systemd/sessions* and
*/run/systemd/users* is quoted and escaped as systemd writes it, so no
value can add a line of its own to a record polkit reads through
sd-login.

A leader of pid 0 means the D-Bus caller. When the bus cannot say which
process that is, *CreateSession* fails with
*org.freedesktop.DBus.Error.Failed*, as systemd-logind does (since
4.11.0); before, it made a session with no leader, which nothing ever
ended.

## Resource limits

The *properties* array of *CreateSession* and *CreateSessionWithPIDFD*
carries the limits **pam_slinit**(8) and **pam_systemd**(8) send when a
module earlier in the PAM stack set *systemd.memory_max*,
*systemd.tasks_max*, *systemd.cpu_weight*, *systemd.io_weight* or
*systemd.runtime_max_sec*. Since 4.9.0 they are applied to the session's
cgroup, as systemd applies them to the session's scope; before, the
array was accepted and ignored.

*MemoryMax* (t, bytes) and *MemoryMaxScale* (u, a share of RAM scaled to 4294967295)
:   *memory.max*.

*TasksMax* (t)
:   *pids.max*.

*CPUWeight* (t, 1 to 10000, or 0 for systemd's *idle*)
:   *cpu.weight*; *idle* sets *cpu.idle* to 1 instead, as systemd does.

*IOWeight* (t, 1 to 10000)
:   *io.weight*, as *default* *N*, and *io.bfq.weight* scaled to BFQ's 1
    to 1000, as systemd writes both: *io.weight* is the iocost
    controller's and does nothing until *io.cost.qos* enables it.

*RuntimeMaxUSec* (t, microseconds)
:   The session is terminated when it runs out, as by *TerminateSession*
    (see above). It is counted on **CLOCK_MONOTONIC** from the session's
    start and kept in the session's record, so a restarted daemon arms
    it again.

18446744073709551615 (*UINT64_MAX*) is *infinity* for *MemoryMax*,
*TasksMax* and *RuntimeMaxUSec* and *unset* for the weights; nothing is
written for it. The controllers a limit needs are enabled in the parent
cgroup's *cgroup.subtree_control* first.

Any other property name, a value of another D-Bus type, and a value out
of systemd's range (*MemoryMax* or *TasksMax* of 0, a weight past 10000)
are refused with *org.freedesktop.DBus.Error.InvalidArgs* before anything
is created, not even a session id; **pam_slinit**(8) then opens the
session again without the properties and logs a warning, so the login
still goes on (**pam_systemd** fails the login instead). A limit that
cannot be written (its controller missing from the kernel, or not
available to the session's cgroup, as in a container whose root cgroup
holds processes) is logged, and the other limits still hold, as systemd's
PID 1 applies a scope's attributes one by one. The limits asked for are
recorded under *limits* in the session's JSON record in
*/run/slinit-logind/sessions*.

The controllers enabled in */sys/fs/cgroup/cgroup.subtree_control* stay
enabled for the rest of the boot: the first session with a *CPUWeight*
puts every top-level cgroup under the *cpu* controller, each competing
with the others by weight. systemd disables a controller again once no
unit needs it; slinit-logind does not.

## What a logout cleans up

Since 4.6.0 the daemon reads the clean-up keys of *logind.conf* (see
**CONFIGURATION**); before, the Manager reported them as fixed values and
nothing read them.

**KillUserProcesses**=, **KillOnlyUsers**=, **KillExcludeUsers**=
:   Whether what is still in a session's scope when the session ends —
    the tmux, the nohup'd job — is stopped as *TerminateSession* stops it.
    The decision is systemd's: a user in **KillExcludeUsers** (root, when
    the key is unset; nobody, when it is there and empty, since 4.23.0)
    never; otherwise, with **KillOnlyUsers** set, only
    the users it lists; otherwise as **KillUserProcesses** says. Default
    *no*. Linger does not change it, as in systemd (elogind exempts a
    lingering user). A user's JSON user
    record decides first when it says (*killProcesses*, since 4.11.0; see
    **User records**).

**RemoveIPC**=
:   Whether the SysV shared memory, semaphores and message queues a user
    owns, and their files under */dev/shm* and */dev/mqueue*,
    are removed when their last session ends. Shared memory a process
    still has attached stays, as does a file system mounted below
    */dev/shm*. Never for a system user (uid
    999 and below) or a lingering one. Default *no*, unlike systemd: there
    a user's long-lived processes run under their own user manager and
    lingering keeps them, while on slinit a user instance outliving its
    session would lose its shared memory with no file edited to ask for
    that. The walk of */dev/shm* is by descriptor and never follows a
    symlink, since the user being cleaned up chose every name in it.

**WallMessages**=
:   The starting value of the *EnableWallMessages* property (since 4.6.0;
    default *yes*, as systemd), set again on every reload. When off, the
    *WallMessage* text is not handed to PID 1 with a shutdown; PID 1's own
    broadcasts are sent either way.

**UserStopDelaySec**=
:   How long a user's service manager outlives their last session before
    it is stopped (since 4.8.0; default 10 seconds, as systemd; *infinity*
    never stops it). A user's JSON user record can set their own
    (*stopDelayUSec*, since 4.11.0). See **User service manager**.

**NAutoVTs**=, **ReserveVT**=
:   Login prompts on demand, as systemd-logind's (since 4.23.0). When one
    of the terminals 1 to **NAutoVTs** (0 to 15) comes to the front and
    nothing uses it, the service *autovt@ttyN* is started, an instance of
    the template the system provides as the service file *autovt* (or of
    the unit *autovt@.service* among the systemd units slinit reads), for
    example:

        type = process
        restart = yes
        command = /sbin/agetty $1 linux

    A terminal that a getty, a display server or a session already holds
    is left alone. Terminal 1 is never started this way, as in systemd:
    it needs a getty or a display manager of its own. **ReserveVT** names
    one more terminal, which is kept in use so that a display server
    looking for a free one does not take it, and gets its prompt unless a
    session is on it.
    Both are 0, off, by default, unlike systemd's 6: a slinit system
    brings its own gettys up. The *NAutoVTs* property reports the number.
    Without an *autovt* service the attempt is logged once per terminal.

**UserTasksMax**=, **DelegateSessionCgroups**=
:   Read and not used. The first was removed from systemd too; the second
    is elogind's.

A key in *[Login]* or *[Sleep]* that neither systemd, elogind nor slinit
has is logged as unknown, with its file and line, and ignored (since
4.23.0; before, a misspelt key was ignored silently).

## User records

Two settings come per user from a systemd JSON user record, as
systemd-logind reads them (since 4.11.0): *stopDelayUSec*, in
microseconds (18446744073709551615 for never), in place of
**UserStopDelaySec**, and *killProcesses*, *true* or *false*, in place
of what **KillUserProcesses**, **KillOnlyUsers** and **KillExcludeUsers**
decide for that user. The record is */etc/userdb/*USER*.user*, or the
first found in */run/userdb*, */run/host/userdb*, */usr/local/lib/userdb*
and */usr/lib/userdb*; it is used when it is a regular file owned by root
and writable by nobody else, its *userName* is the user's and its *uid*,
if given, theirs. *perMachine* sections that match this machine's id or
hostname override the top level. **pam_slinit**(8) applies the rest of
the record at login (umask, environment, language, limits); the per-user
slice limits systemd-logind takes from a record (*memoryMax*, *tasksMax*
and the like) are not applied, as sessions are not under the user's
slice here.

## Linger

*SetUserLinger*, which **loginctl enable-linger** calls, is kept where
systemd keeps it, an empty file per user under
*/var/lib/systemd/linger*, named as systemd names it: the user name with
C escapes, *DOM\\\\bob* for *DOM\\bob* (since 4.23.0; a file with the plain
name, which was written before, still counts). elogind's
*/var/lib/elogind/linger* is read too, and disabling removes the user from both (since 4.6.0; before, the
call answered success and kept nothing). The user's *Linger* property
reports it. A uid of 4294967295 (*UID_INVALID*), which systemd's
**loginctl enable-linger** sends with no user named, is the user of the
caller's session, as in systemd; it was refused *NoSuchUser*. A lingering user's service manager, where the system has
one, runs from boot and is not stopped at their last logout (see **User
service manager**); lingering also exempts the user from **RemoveIPC**.

Since 4.15.0 a user exists, as in systemd, for as long as they have a
session, they linger, or **UserStopDelaySec** has not run out since their
last session ended: a lingering user is added at start-up and on
**loginctl enable-linger** (*UserNew*), and so appears in *ListUsers*,
*GetUser*, **loginctl user-status** and */run/systemd/users/UID* whether
logged in or not; anyone else stays after their last logout until the
delay has passed, for good with *infinity*, and is then removed
(*UserRemoved*). Before, a user was removed at their last logout and a
lingering user who was not logged in did not exist. *State* is systemd's
(*user_get_state*): *active* while one of the user's sessions is in the
foreground, *online* while they have one, *lingering* when they have
none and linger, *closing* when they have none and wait out the delay;
the service manager's own sessions (classes *manager*, *manager-early*)
do not count. Only the user's record changes with this: who is killed
at logout, the user's slice and **RemoveIPC** still act at the last
logout.

The file descriptor *CreateSession* returns is a placeholder, as it is in
systemd since v258: a session no longer ends when it is closed. Before
3.16 it was the read end of a FIFO under */run/slinit-logind/sessions*,
which nothing watched.

A lingering user who is not known when slinit-logind starts, because they
come from LDAP or sssd and that is not up yet, is looked up again several
times in the first ten minutes (since 4.23.0).

## User service manager

systemd-logind has PID 1 start *user@UID.service*, the user's own
service manager, for their first session, and stop it once their last
session has been gone **UserStopDelaySec**. slinit-logind does the same
with the slinit service *user-manager@UID* (since 4.8.0): for the first
session of the classes systemd starts it for (*user*, *user-early*,
*greeter*, *lock-screen*, *background*), for a session promoted from
*user-incomplete* to *user*, for a lingering user at its start and on
**loginctl enable-linger**, with the user's runtime directory made
first. As systemd picks a light class for them by default, a system
account (uid 999 and below) gets none for a *background* session (cron)
or a non-graphical *user* one (**su**, **ssh**); root gets one for a
*user* session (systemd's *user-early*). A login within the delay keeps
it, and so does a session still open when the delay runs out. The calls
go to PID 1 through **slinitctl**, which is not waited for:
*CreateSession* answers at once. Those of one user are made one at a
time, each checking when it runs that it is still wanted, so a start
and a stop cannot overtake each other. A stop still waiting when
slinit-logind restarts is made after another full **UserStopDelaySec**.

*TerminateUser* and the user object's *Terminate* stop the manager too, at
once and whether or not the user lingers, as systemd-logind's do (since
4.23.0; before, it was left to **UserStopDelaySec**, and a lingering
user's ran on). Linger stays enabled: the manager starts again at the
user's next login, on **loginctl enable-linger**, or when slinit-logind
starts.

The lingering users' managers are started four at a time (since
4.15.0): at start-up each lingering user's start is a **slinitctl**
process and a request to PID 1, and with hundreds of lingering users all
of them ran at once. A login's own start and every stop do not wait for
them, so a user logging in while the lingering users' managers start
waits at most for a call of their own user already under way. A user
has at most one such start queued or running: enabling linger again
while one is starts nothing more, and once it has returned starts the
manager again (one that died comes back), as in systemd. Starts still
waiting when the daemon exits are not made.

The user object's *Service* property and the *Service* of *ListUsers*
over Varlink name *user-manager@UID* (since 4.24.0; the property was
empty and the field left out). As with systemd's *user@UID.service* it is
the name alone: it is there whether or not the manager runs.

What *user-manager@UID* runs is the system's to provide, as the service
file *user-manager* (a template's file is its base name, as in dinit;
*user* would collide with the *user* directories below). Without one
nothing is started, and a user instance started another way
(**turnstile**, a session's own **slinit \--user**) is not disturbed. A
template **run-as** takes the instance's argument (see
**slinit-service**(5)):

    type = process
    run-as = $1
    command = /usr/bin/env XDG_RUNTIME_DIR=/run/user/$1 /usr/bin/slinit --user

**slinit \--user** exits when it finds no *boot* service. Besides the
user's own *~/.config/slinit.d* it reads */etc/slinit.d/user* and
*/usr/lib/slinit.d/user*, so a system that provides *user-manager* ships
a *boot* there (a *type = internal* is enough), which a user's own
*boot* overrides.

# FILES

*/etc/slinit/logind.conf*, */etc/slinit/sleep.conf*, and their
*\*.conf.d/* drop-in directories (also under */run*, */usr/local/lib*,
*/usr/lib*, and elogind's namespace)
:   The configuration; see **CONFIGURATION** and **sleep.conf**.

*/run/slinit-logind/sessions/*<id>*.json*
:   One record per session; a superset of what the wire exposes.

*/run/slinit-logind/inhibitors/*
:   The inhibitor locks, a FIFO and a state file each, mode 0700 (see
    **Inhibitors**).

*/run/slinit-logind/users/*<uid>*.json*, */run/slinit-logind/seats/*
:   The rest of the daemon's own state. Private: the layout is not a
    stable interface, and nothing outside slinit-logind should parse
    it.

*/run/systemd/sessions/*, */run/systemd/users/*,
*/run/systemd/seats/*
:   The libelogind / libsystemd compatibility tree. These records *are*
    a stable interface, because other projects read them. Desktop
    stacks probe this tree at startup and refuse to spawn a greeter if
    it is missing, so the daemon creates it on launch the way elogind
    does. Since 4.11.0 they are written as systemd writes them:
    *REALTIME=* in microseconds (seconds before), in a user's record
    too; no *MONOTONIC=0*; no *LEADER=* when there is no leader; and
    *EXTRA_DEVICE_ACCESS=* when the session has extra device access. A
    script that read *REALTIME=* as seconds must divide by 10^6.

*/run/systemd/io.systemd.Login*
:   The Varlink socket (since 4.11.0); see **VARLINK INTERFACE**.

*/run/systemd/inaccessible/*
:   Immutable placeholders for services that request *PrivateDevices*
    or *InaccessibleDirectories*, so a unit migrated from systemd does
    not fail on its bind-mount step.

*/usr/share/dbus-1/system.d/org.freedesktop.login1.slinit-logind.conf*
:   The bus policy (since 4.3.0): root may own the name, and everyone may
    call the methods systemd-logind's policy opens to everyone; the
    daemon then decides each call (**Who may call what**). Named after
    the daemon so it installs beside elogind's own file.

*/usr/share/dbus-1/system.d/org.freedesktop.systemd1.slinit-logind.conf*
:   The bus policy for the systemd1 stub: root may own the name and call
    everything; everyone may call *GetUnitByPID* and *GetUnitByPIDFD*,
    which polkitd asks on every check (since 4.5.1). It holds no deny:
    the daemon owns both names on one connection, where a deny for one
    would refuse the other.

*/usr/share/polkit-1/actions/org.freedesktop.login1.slinit-logind.policy*
:   Declares the actions the daemon asks polkit about, with systemd's ids
    and defaults: *org.freedesktop.login1.chvt* (since 4.3.0), and since
    4.5.0 *power-off*, *reboot*, *halt*, *suspend* and *hibernate*, each
    with its *-multiple-sessions* and *-ignore-inhibit* form, and since
    4.15.0 the ten *inhibit-\** actions and *set-wall-message*.

*/usr/lib/udev/rules.d/70-slinit-uaccess.rules*, *71-slinit-seat.rules*,
*73-slinit-seat-late.rules*
:   Tag the devices for **DEVICE ACCESS** and run the hotplug helper
    (since 4.3.0), for *xaccess-* tagged devices too (since 4.11.0).
    Their names differ from elogind's so both packages install
    together, and so dracut does not copy them into the initramfs,
    where nothing needs them.

Note the absence of */run/systemd/system* — see **What it is not**
above.

# SLEEP, LID AND POWER KEYS

Suspending is not a one-line write to */sys/power/state*. A machine that
sleeps without announcing it wakes with an unlocked desktop, because the
screen locker never heard: every locker waits for the
*PrepareForSleep(true)* signal and locks in response.

So every sleep — *Suspend*, *Hibernate*, *HybridSleep*,
*SuspendThenHibernate* and the *Sleep* dispatcher — goes through one
sequence (since 2.5.1):

1. a *block* inhibitor on *sleep* refuses the request, naming the holder
   and its pid in the error so an operator knows what to go and close;
2. *PrepareForSleep(true)* is emitted and the *PreparingForSleep*
   property becomes true;
3. *delay* inhibitors on *sleep* are waited out, capped by
   **InhibitDelayMaxSec**;
4. **slinitctl suspend** hands the request to PID 1, which runs the sleep
   hook, writes the kernel state, and runs the hook again on wake —
   see **slinit**(8);
5. *PrepareForSleep(false)* is emitted, whether the sleep succeeded or
   not, so a locker is never left believing one is still pending.

One sleep runs at a time (since 4.0.3): a request made while another is
in flight is refused with *org.freedesktop.login1.OperationInProgress*,
as systemd-logind refuses it. Before, both ran, and the first one's
*PrepareForSleep(false)* was announced while the second was under way.

A slinit-logind that ended after step 2 leaves it to the next one to emit
*PrepareForSleep(false)* (since 4.25.0), which it does when it starts. It
cannot tell whether PID 1 is still at step 4: when the daemon is restarted
while a sleep hook or a **SuspendByUsing**= program runs ahead of the kernel
write, *PrepareForSleep(false)* comes before the machine sleeps, and nothing
is emitted when it wakes. Do not restart the daemon from a sleep hook.

Step 4 matters beyond tidiness. There used to be three independent
writers of */sys/power/state* — this daemon, its *Sleep* dispatcher, and
**slinitctl suspend** — so which door a request came through decided
whether anything else happened. There is one now.

*HybridSleep* and *SuspendThenHibernate* do what their names say (since
4.6.0; before, they were performed as hibernate and suspend). Hybrid
sleep asks PID 1 for its *hybrid* state: the image is written, then the
machine suspends to RAM instead of powering off, and wakes from RAM, or
from the image if power was lost. Suspend-then-hibernate suspends with
a wake alarm (a *CLOCK_BOOTTIME_ALARM* timer, as systemd's, which
leaves any other RTC alarm alone) set to **HibernateDelaySec**; if the
alarm is what woke the machine, it hibernates, and a user who
wakes it first just has it back. *PrepareForSleep* brackets the whole
operation once. *CanHybridSleep* needs hibernation and a *suspend* mode
in */sys/power/disk*; *CanSuspendThenHibernate* a suspend state,
hibernation and a wake alarm.

## sleep.conf

Read at start-up from the first of */etc/slinit/sleep.conf* and
*/etc/elogind/sleep.conf* that exists, **[Sleep]** section, in systemd's
format (since 4.6.0), then from the *sleep.conf.d/\*.conf* drop-ins in the
same directories and order as *logind.conf.d* (see **CONFIGURATION**).
Re-read with *logind.conf*.

**AllowSuspend**=, **AllowHibernation**=, **AllowHybridSleep**=,
**AllowSuspendThenHibernate**=
:   Whether each sleep is offered. A disallowed one answers *na* to its
    *Can...* query and *org.freedesktop.login1.SleepVerbNotSupported* to
    the call, before anything is announced. The last two also need both
    suspend and hibernation allowed, as in systemd.

    Hibernation, and with it hybrid sleep and suspend-then-hibernate, also
    answers *na* (since 4.22.0) with no swap to write the image to, a zram
    one not counting, or with no resume device (*/sys/power/resume* is
    *0:0*: no **resume=** on the kernel command line, and none set by the
    initramfs), since the session would be lost at the next boot. systemd
    refuses both as well. **HibernateByUsing** programs are tried anyway.

**SuspendState**=
:   The kernel states a suspend may use, in order of preference; the
    first one */sys/power/state* lists is used. Default *mem standby
    freeze*. As in systemd (since 4.14.0), the key is a list: repeated,
    it adds to the list a file set, and empty, it goes back to the
    default; *disk* is not a suspend state and is dropped with a warning.
    A list left empty that way offers no suspend: *CanSuspend* answers
    *na* and *Suspend* is refused.

**HibernateDelaySec**=
:   How long suspend-then-hibernate stays suspended. Default 2 hours,
    systemd's when it cannot estimate the battery.

**MemorySleepMode**=, **HibernateMode**=
:   Written to */sys/power/mem_sleep* before a suspend (or a hybrid
    sleep) and to */sys/power/disk* before a hibernation: the first of
    the listed modes the kernel takes (*s2idle*, *shallow*, *deep*;
    *platform*, *shutdown*, *reboot*, ...). None taken refuses the sleep
    before it starts. **MemorySleepMode** unset leaves the kernel's
    choice alone. **HibernateMode** defaults to systemd's *platform
    shutdown* (since 4.14.0; before, unset left the kernel's choice), and
    set empty it leaves the kernel's choice; *suspend* in it is warned
    about, hybrid sleep being the operation for that. As in systemd's
    *sleep_supported* (since 4.14.0), a sleep whose mode the kernel does
    not list answers *na* to its *Can...* query: a suspend whose
    **SuspendState** includes *mem*, and a hybrid sleep, need a
    **MemorySleepMode** in */sys/power/mem_sleep*; a hibernation needs a
    **HibernateMode** in */sys/power/disk*; suspend-then-hibernate needs
    both.

**HibernateOnACPower**=
:   With *no*, suspend-then-hibernate only hibernates on battery: an alarm
    that finds the machine on AC puts it back to sleep for another
    **HibernateDelaySec**. Default *yes*.

**SuspendByUsing**=, **HibernateByUsing**=
:   elogind's (since 4.14.0): programs to run instead of writing
    */sys/power/state*, for a suspend, and for a hibernation or a hybrid
    sleep; suspend-then-hibernate uses each for its half. They are tried
    in turn, with no arguments, until one exits 0, and the state is
    written when none does, as in elogind. PID 1 runs them between its
    sleep hooks (**slinitctl suspend \--using**, see **slinitctl**(8)),
    so the hooks still bracket the sleep. Unlike elogind, which looks a
    bare name up in *PATH*, each must be an absolute path; one that is
    not, or one past the eighth, is reported at load and left out, and
    one not executable at load is reported and kept. PID 1 runs only a
    program that, with every directory on the way to it, is owned by
    root and writable by no one else, in a process group of its own;
    it kills one still running after 5 minutes awake, with what it
    started, and then fails the sleep without writing the state. A repeated key adds to
    the list; an empty one clears it.

**SuspendEstimationSec**=
:   Read (since 4.14.0) and reported at load as having no effect. In
    systemd it is how long suspend-then-hibernate stays suspended between
    battery readings while it learns the discharge rate, with
    **HibernateDelaySec** unset; slinit-logind does not estimate the
    battery, and **HibernateDelaySec** is the whole suspend.

**SuspendMode**=, **HibernateState**=, **HybridSleepState**=, **HybridSleepMode**=
:   Removed from systemd and elogind, which ignore them; reported at load
    with systemd's message and ignored (since 4.14.0). A hibernation and
    a hybrid sleep always write *disk*, and a hybrid sleep's
    */sys/power/disk* mode is always *suspend*.

**AllowSuspendInterrupts**=, **AllowPowerOffInterrupts**=,
**BroadcastSuspendInterrupts**=, **BroadcastPowerOffInterrupts**=
:   elogind's: with *yes*, a *system-sleep* or *system-shutdown* script
    that fails, or prints a line starting *error*, *failed*, *critical*
    or *cancelled*, cancels the operation, and the cancellation is walled
    unless the **Broadcast** key says *no*. Here those scripts are run by
    PID 1 (see **slinit**(8)), and a failing one is logged and never
    cancels anything: elogind's default, *no*. An **Allow** key set to
    *yes* and either **Broadcast** key are reported at load as having no
    effect (since 4.14.0); *no* is what is done, and is accepted quietly.

**HandleNvidiaSleep**=
:   elogind's (since 4.14.0; before, not read). With *yes*, each sleep
    tells the proprietary NVIDIA driver itself: */proc/driver/nvidia/suspend*
    is opened first, and a sleep that cannot open it is refused; the
    console is moved from the active session's VT to VT 63, the driver
    is told *suspend* (or *hibernate*, for a hibernation or a hybrid
    sleep), PID 1 is asked to sleep, and after the wake the driver is told
    *resume* and the VT given back. The session is the caller's, or for
    root, a key or the lid, root's or else the first user's with one, as
    in elogind. A write that fails is logged and the sleep goes on, as in
    elogind; one the driver does not answer within 60 seconds refuses
    the sleep (elogind waits for ever), and the driver is told *resume*
    when it does answer. Unlike elogind, which does this between the
    sleep hooks and the kernel write, it is done before the hooks and
    after them, where systemd's *nvidia-suspend* and *nvidia-resume*
    services do it. Default *no*. It is for a driver too old to ship its
    own sleep script: the script Void's package installs in elogind's
    *system-sleep* directory (*/usr/libexec/elogind/system-sleep*) is run
    by PID 1 (see **slinit**(8)), and with both the driver would be told
    twice; elogind's manual says the same.

## Shutdown

*PowerOff*, *Reboot* and *Halt*, and the power key bound to one of
them, take the shutdown half of the same sequence (since 4.6.0):

1. a *block* inhibitor on *shutdown* refuses the call, unless the caller
   may override it (see **Who may call what**);
2. *PrepareForShutdown(true)* and *PrepareForShutdownWithMetadata(true,
   {"type": KIND})* are emitted, KIND being *poweroff*, *reboot*,
   *halt*, *kexec* or *soft-reboot* (the last two from *RebootWithFlags*
   with *SD_LOGIND_REBOOT_VIA_KEXEC* or *SD_LOGIND_SOFT_REBOOT*, since
   4.6.0, run as **slinit-shutdown -k** and **-s**), and the *PreparingForShutdown* and
   *PreparingForShutdownWithMetadata* properties change with them;
3. the method replies, as systemd-logind's does, and in the background
   *delay* inhibitors on *shutdown* are waited out, capped by
   **InhibitDelayMaxSec**;
4. **slinit-shutdown** hands the request to PID 1.

This is the one warning a desktop gets: session managers save their
state on it, and a client that needs the time holds a *delay* lock on
*shutdown* until it is done. Before 4.6.0 nothing was announced and such
a lock guarded nothing.

If PID 1 refuses the request, *PrepareForShutdown(false)* withdraws the
warning, so no client stays in "about to go down" mode on a machine that
is staying up. One shutdown runs at a time: a second request while one
is under way is refused with *org.freedesktop.login1.OperationInProgress*.

A shutdown asked of PID 1 directly — **slinitctl reboot**,
**slinit-shutdown**, a scheduled shutdown firing — does not pass through
this daemon and is not announced.

## Inhibitors

*Inhibit(what, who, why, mode)* returns a descriptor. The lock lasts
until that descriptor is closed — there is no release method, which is
the point: a client that crashes cannot leave a machine permanently
unsuspendable.

*what* is a colon-separated list of *shutdown*, *sleep*, *idle*,
*handle-power-key*, *handle-suspend-key*, *handle-hibernate-key*,
*handle-lid-switch*, *handle-reboot-key*. An unrecognised class is an
error rather than a lock that silently guards nothing.

*mode* is *block*, which refuses the operation, *block-weak* (since
4.6.0, systemd 257's), which refuses it too but not to the holder's own
user nor to root unless the caller sets
*SD_LOGIND_ROOT_CHECK_INHIBITORS* (the old meaning of *block*), or
*delay*, which asks for time before it. *BlockWeakInhibited* lists the
classes weak locks cover. A locker takes a delay lock, locks the screen when it
sees *PrepareForSleep(true)*, then closes the descriptor to say it is
done — which is why closure is detected per sleep rather than per
session.

The descriptor is the write end of a FIFO in
*/run/slinit-logind/inhibitors/*, as systemd hands out; the daemon
holds the read end and a state file beside it. A lock therefore
survives a restart of slinit-logind (since 4.15.0; before, a restart
dropped every lock): the new daemon reloads each one, drops those whose
holder let go meanwhile, loads no more than **InhibitorsMax**=, and
removes whatever else is in the directory. The directory is used only
when it is a real directory owned by root that neither group nor others
may write; otherwise nothing in it is read, a message says so, and
locks are held in memory as before. Each user's locks may keep at most
1 MiB of state there (*/run* is memory, and *who* and *why* may be
4096 bytes each); a lock past that is still granted, held in memory
only, and does not survive a restart — said once each time a user
reaches it. The budget is per user, so one user's locks cannot keep
another's screen locker from surviving a restart.

Enforcement covers sleep, shutdown and the key handlers below: a *delay*
lock on *shutdown* holds back a power-off, reboot or halt asked of this
daemon, and a *block* lock refuses one outright — for root too — unless
the caller set *SD_LOGIND_SKIP_INHIBITORS* in a *\*WithFlags* call
(**loginctl -i**, **systemctl --check-inhibitors=no**); then root may go
ahead and anyone else needs polkit's *-ignore-inhibit* action (see **Who
may call what**). That is systemd 257's rule, since 4.6.0; before, root
ignored block locks, and polkit was asked to override one whether or not
the caller meant to. The flags of the *\*WithFlags* calls are checked as
systemd checks them: an unknown bit, or a kexec or soft-reboot flag on
anything but a reboot, is *InvalidArgs*. A *block* lock on *idle* keeps the
machine from counting as idle (see **Idleness**). **loginctl
list-inhibitors** shows every lock.

# CONFIGURATION

Read at start-up, and again on *SIGHUP* or the manager's *Reload*
method (since 4.6.0; root only), which **slinit-loginctl daemon-reload**
calls. The main file is the first of these that exists:

*/etc/slinit/logind.conf*
:   slinit's own.

*/etc/elogind/logind.conf*
:   read when the above is absent, so a machine migrating off elogind
    keeps its settings without the operator copying them.

Then the drop-ins, as systemd reads them: every *\*.conf* file in a
*logind.conf.d/* directory under, highest priority first,

    /etc/slinit/      /etc/elogind/
    /run/slinit/      /run/elogind/
    /usr/local/lib/slinit/  /usr/local/lib/elogind/
    /usr/lib/slinit/  /usr/lib/elogind/

(read row by row, left to right). A drop-in hides a file of the same
name in every directory below it, so an administrator's
*/etc/slinit/logind.conf.d/50-lid.conf* replaces a vendor's
*/usr/lib/slinit/logind.conf.d/50-lid.conf*; a drop-in that is a
symbolic link to */dev/null* masks the name. The drop-ins left are
applied after the main file in the order of their file names,
whichever directory each came from, and a key set again later wins.
Drop-ins apply with or without a main file. elogind's directories are
read too, so the drop-ins an elogind package or its administrator
installed keep applying, as its main file does. Hidden files, other
suffixes and anything but a regular file are skipped; a file or
directory that exists and cannot be read (or a file over 1 MiB) is
reported on stderr, never skipped in silence. With **--debug** the
files read are logged in the order applied. Before drop-ins were read,
a *logind.conf.d* file was ignored without a word.

The format is systemd's *logind.conf*: an INI file whose **[Login]**
section holds the keys. Keys outside that section are ignored, as are
keys inside it that this daemon has no opinion on. A value that does not
parse is reported on stderr and the default kept — the daemon never
refuses to start over one bad line, because that would take the desktop
with it.

**HandleLidSwitch**=, **HandleLidSwitchExternalPower**=,
**HandleLidSwitchDocked**=
:   What to do when the lid shuts. Docked wins over external power: a
    docked laptop with the lid shut is a desktop. "Docked" is systemd
    263's: a dock switch says so, or a device with the udev tag *docked* is
    there (since 4.22.0; *TAG+="docked"* in a rule matching a device built
    into the docking station, which then counts with nothing plugged into
    it), or at least one external display (HDMI,
    DisplayPort, DVI, VGA, ...) is being driven, or one is plugged in but
    asleep and an external keyboard (USB or Bluetooth, or what udev marks
    *ID_INTEGRATION=external*) is attached too — a cable alone is too weak
    a sign, and without the keyboard a laptop on a desk would suspend the
    moment its monitor blanked (since 4.6.0; only the dock switch counted
    before, which no USB-C or HDMI monitor reports). The *Docked*
    property reports the same. An unset
    **HandleLidSwitchExternalPower** follows **HandleLidSwitch**, as in
    systemd, so one key covers a machine that behaves the same on
    battery and mains — but an explicit *ignore* there is a decision and
    is honoured.

    While the lid stays closed its action is checked again, about once
    a second, as systemd does (since 4.15.0; only the closing event
    counted before): a lid closed during the holdoff after start-up or a
    resume, or that read closed when the daemon started, is acted on when
    the holdoff ends; one closed while docked, when the machine is
    undocked; one held back by a *handle-lid-switch* lock or a *block*
    lock, when the lock goes. *lock* and *secure-attention-key* act on the
    closing event only. A re-check reads the switch itself before it acts,
    so an opening still queued when the machine wakes is not mistaken for
    a lid that stays shut, and it opens no input device: the dock switch
    is followed on the devices the watcher holds. What keeps a re-check
    from acting is logged only with **--debug**; a sleep or shutdown it
    starts that fails is logged, once for the same failure in a row.

**HandleSecureAttentionKey**=
:   What Ctrl+Alt+Shift+Esc does, the Secure Attention Key (since 4.6.0,
    as systemd 257). *secure-attention-key* emits the manager's
    *SecureAttentionKey(seat, seat_path)* signal, which a display manager
    answers with its login screen; any other action does that action. No
    block lock holds it back. Default *ignore*, as every key here: with
    it set the watcher also reads the keyboards that have an Esc key,
    which slinit does not do unasked (systemd's default is
    *secure-attention-key*). The four keys must be held on one keyboard,
    and the signal names the seat that keyboard is on; a seat there is
    not gets none.

**HandlePowerKey**=, **HandleSuspendKey**=, **HandleHibernateKey**=,
**HandleRebootKey**=
:   What to do when the corresponding key is pressed (the reboot key,
    *KEY_RESTART*, since 4.6.0; *KEY_POWER2* is a power key too, as in
    systemd, since 4.15.0). The action runs on key-down, or on
    release when the key has a long-press action. A key, the lid or
    **IdleAction** asking for a sleep this machine cannot do, or that
    sleep.conf does not allow, suspends it instead when it can do that
    (since 4.22.0), as in systemd.

**PowerKeyIgnoreInhibited**=, **SuspendKeyIgnoreInhibited**=,
**HibernateKeyIgnoreInhibited**=, **RebootKeyIgnoreInhibited**=,
**LidSwitchIgnoreInhibited**=
:   Whether the key's or the lid's action goes through a *block* lock on
    what it does (*shutdown* for power-off, reboot and halt, *sleep* for
    the sleeps), as in systemd (since 4.6.0). Defaults: *no* for the keys,
    *yes* for the lid — closing it is the user asking for sleep over
    whatever a video player asked for. The key's own lock
    (*handle-power-key*, *handle-lid-switch*, ...) counts whatever this
    key says, but only while the holder's session is in the foreground,
    or the holder is in no session, as in systemd (since 4.15.0; a lock
    from a session in the background held the key back too before, and a
    lock whose taker is unknown counted). Before
    4.6.0 the keys ignored *shutdown* and *sleep* block locks, and the lid
    honoured *sleep* ones.

**HandlePowerKeyLongPress**=, **HandleSuspendKeyLongPress**=,
**HandleHibernateKeyLongPress**=, **HandleRebootKeyLongPress**=
:   What to do when the key is held for five seconds, instead of its
    short action, as in systemd (since 4.6.0). A key with one waits for
    the release before running its short action, so a hold that powers
    off does not first suspend.

    Accepted actions: *ignore*, *poweroff*, *reboot*, *halt*, *kexec*,
    *soft-reboot*, *suspend*, *hibernate*, *hybrid-sleep*,
    *suspend-then-hibernate*, *sleep*, *lock* (*kexec*, *soft-reboot* and
    *sleep* since 4.15.0, as in systemd; *sleep* performs what
    **SleepOperation**= picks). An unknown action, *factory-reset*
    included, is reported and treated as *ignore* — a typo that
    silently became *poweroff* is the worst available outcome.

**SleepOperation**=
:   The sleeps the *sleep* action and the *Sleep* method may perform
    (since 4.15.0, systemd 256's): a list of *suspend*, *hibernate*,
    *hybrid-sleep* and *suspend-then-hibernate*. They are tried in
    systemd's fixed order — *suspend-then-hibernate*, *hybrid-sleep*,
    *suspend*, *hibernate* — whatever the order written, and the first
    that **sleep.conf** allows and the machine supports is performed, as
    that method: its own authorization and polkit action. None supported
    is *SleepVerbNotSupported*, and *CanSleep* answers *na*. A word that
    is not one of the four is reported and skipped; an empty list is the
    default. A later assignment replaces an earlier one. The default is
    *suspend*, **not** systemd's *suspend-then-hibernate suspend
    hibernate*: *Sleep* always suspended before, and a machine able to
    hibernate would otherwise start hibernating after
    **HibernateDelaySec**= on upgrade with nothing asking for it. The
    *SleepOperation* property reports the list in force, in that order
    (before 4.15.0 it listed what */sys/power/state* offered).

**HoldoffTimeoutSec**=
:   How long the lid is left alone after start-up and after each
    wake, whoever asked for the sleep (before 4.15.0, only after a sleep
    the lid or a key started). Default 30. This is not politeness: a lid switch that still
    reads *closed* as the machine resumes would suspend it again at once,
    which an operator experiences as a laptop that will not wake up.
    Opening the lid clears the window early.

**InhibitDelayMaxSec**=
:   How long a sleep or a shutdown waits for *delay* inhibitors to clear. Default 5,
    matching systemd, because lockers are written against that number.
    Timing out proceeds with the sleep: a locker that crashed holding a
    lock must not keep a lid-shut laptop awake. Until 4.0.3 the value was
    reported as *InhibitDelayMaxUSec* but a sleep always waited 5.

**KillUserProcesses**=, **KillOnlyUsers**=, **KillExcludeUsers**=, **RemoveIPC**=
:   What a logout cleans up; see **What a logout cleans up**. Booleans
    take systemd's spellings (*yes*, *no*, *true*, *off*, ...); the user
    lists are space-separated.

**IdleAction**=, **IdleActionSec**=
:   What to do once the machine has been idle (see **Idleness**) for
    **IdleActionSec**, default 30 minutes (since 4.6.0). The actions are
    those of the keys above; the default is *ignore*, as in systemd, and
    with *ignore* nothing polls. The action runs once per idle period and
    again only after another full **IdleActionSec**, so a laptop that wakes
    still idle is not put straight back to sleep; *lock* is not repeated
    while the machine stays idle. 0 or *infinity* turns the action off. A *block* inhibitor on
    what the action would do (*sleep*, or *shutdown*) skips it, and a
    *block* lock on *idle* keeps the machine from counting as idle at all.

**StopIdleSessionSec**=
:   End a user session (not a greeter or lock screen) once it has been
    idle (see **Idleness**) that long, as *TerminateSession* would
    (since 4.6.0). Default *infinity*, never.

**DesignatedMaintenanceTime**=
:   A calendar expression (the forms of **start-on-calendar** in
    **slinit-service**(5): *daily*, *Sun 04:00*, *\*-\*-\* 03:00*) naming
    the maintenance windows, as systemd 257's. A *ScheduleShutdown*
    asking for the next window (*UINT64\_MAX*, **systemctl reboot
    \--when=auto**) waits for the next time it names; with none left (a
    past year) it fails with
    *org.freedesktop.login1.DesignatedMaintenanceTimeNotScheduled*. It
    is the *DesignatedMaintenanceTime* property, as written. An
    expression that does not parse is a warning and ignored; empty
    resets it. Without it such a request is a minute from now, as
    before.

**SessionsMax**=
:   How many sessions may exist at once, counting every session, greeters
    and those closing. Default 8192, as in systemd. Past it D-Bus
    *CreateSession* and *CreateSessionWithPIDFD* fail with
    *org.freedesktop.DBus.Error.LimitsExceeded* ("Maximum number of
    sessions (N) reached, refusing further sessions.") and Varlink with
    *io.systemd.Login.TooManySessions*, after the *SessionBusy* checks,
    so a nested **su** is still told it has nothing to open. Before this
    key was read there was no limit.

**InhibitorsMax**=
:   How many inhibitor locks may be held at once. Default 8192, as in
    systemd. Each lock holds a descriptor here, so the cap in force is at
    most a quarter of the daemon's descriptor limit (1024 under the
    kernel's default 4096); the *InhibitorsMax* property reports the cap
    in force. Lowering it on reload keeps the locks already held. The
    last quarter is not for a user, other than root, who holds half of
    the cap or more (since 4.25.0): anyone may take a delay lock, and
    the next user's screen locker needs one too.

    Both take a non-negative decimal integer; anything else is reported
    and the previous value kept.

**RuntimeDirectorySize**=, **RuntimeDirectoryInodesMax**=
:   The size and inode count of the tmpfs mounted on a user's runtime
    directory, */run/user/UID*, when their first session opens (or a
    lingering user's manager starts) and the directory is empty and not
    yet a mount point. **RuntimeDirectorySize** is a percentage of
    physical memory (*10%*, *12.5%*, *5‰*) or a base-1024 size (*512M*,
    *1.5G*), rounded to whole pages; zero, over 100% or anything else is
    reported and the previous value kept. Default 10% of RAM.
    **RuntimeDirectoryInodesMax** is a base-1024 count (*64K*); *0* is
    tmpfs's "no limit". Its default is one inode per 4 KiB of
    **RuntimeDirectorySize**, rounded up (since 4.21.0; before, of the
    default size, whatever was set). An empty value puts either
    back to its default. The properties of the same names report what is mounted. A
    change applies to runtime directories mounted after it: one already
    mounted keeps its size until reboot.

**SessionCgroupPrefix**=
:   elogind's: the cgroup under which sessions are made. slinit-logind
    makes every session at the cgroup root, */sys/fs/cgroup/ID*, which is
    the layout libelogind's *sd_pid_get_session* parses; a non-empty value
    is reported at load and ignored, and the empty one is accepted (since
    4.14.0). The read-only *SessionCgroupPrefix* property is *""*, what
    is in force, which libelogind reads to find a process's session.

The timeouts take systemd's time spans (*30min*, *1h 30s*), a bare
number of seconds, or a Go duration such as *1500ms*.

## Every handler defaults to off

With no configuration file, every **Handle*** key and the lid switch are
*ignore*, which is **not** systemd's default — it powers off on the power
key and suspends on lid close.

The difference is deliberate. Turning those on would change what the
hardware does the moment this daemon gained a watcher, on every existing
installation, with no file edited to ask for it. An operator opts in.

It is also frequently the better answer on a desktop: GNOME's
settings-daemon and XFCE's power manager both read these properties to
decide whether logind already owns a key, and *ignore* tells them to
handle it themselves — which they do, with a UI and a user setting.
Configure these for a bare window manager, or when you want the policy to
hold with no session running.

# SCHEDULED SHUTDOWN

systemd-logind keeps the timer of a scheduled shutdown itself. slinit
already has one, in PID 1, which **slinitctl shutdown reboot +10** and
the **shutdown**(8) shim use: it walls the countdown to every terminal,
writes */run/nologin* five minutes ahead and answers **slinitctl shutdown
--status**. A second timer here would be a second truth, so
*ScheduleShutdown*, *CancelScheduledShutdown* and the *ScheduledShutdown*
property are a client of PID 1's (since 4.6.0):

- *ScheduleShutdown(type, usec)* takes systemd's types *poweroff*,
  *reboot*, *halt*, *kexec* and *soft-reboot*, and a time in microseconds
  since the epoch. It replaces whatever was scheduled, as in systemd. A
  time already past is a shutdown now, which for *poweroff*, *reboot* and
  *halt* is announced as *PowerOff* announces it (see **Shutdown**). A
  later time is announced too: *InhibitDelayMaxSec* and a second before
  it, this daemon emits *PrepareForShutdown(true)* and waits out delay
  locks, and PID 1's timer then shuts down at the time given (since
  4.6.0; before, a scheduled shutdown warned no one). A cancel withdraws
  the warning, as does the machine still being up 30 seconds after the
  time. *UINT64\_MAX* is systemd's "next maintenance window": the next
  time **DesignatedMaintenanceTime**= names, or a minute from now without
  it. The
  *dry-\** types, which wall a countdown and then do nothing, are refused
  with *org.freedesktop.DBus.Error.NotSupported*: PID 1 has no such mode;
  **slinitctl shutdown -k** is the warning-only command.
- *ScheduledShutdown* reports what PID 1 has scheduled, whoever scheduled
  it, as *(type, usec)*, or *("", 0)*. A desktop therefore sees a reboot
  scheduled from a terminal.
- *CancelScheduledShutdown* cancels it and returns whether there was
  anything to cancel.
- *SetWallMessage(message, enable)* sets the *WallMessage* and
  *EnableWallMessages* properties. While enabled, the message is handed
  to PID 1 with the schedule and appended to its broadcasts; PID 1 walls
  its own countdown either way. With an immediate shutdown it is
  broadcast when the shutdown is announced (since 4.22.0).

Scheduling and cancelling are decided as the shutdown itself is (see
**Who may call what**): being allowed to cancel a reboot is being allowed
to decide whether the machine reboots. *kexec* and *soft-reboot* are
root's. A scheduled shutdown that fires does so in PID 1 and is not
announced with *PrepareForShutdown*.

# D-BUS INTERFACE

Bus name *org.freedesktop.login1*, object */org/freedesktop/login1*,
interface *org.freedesktop.login1.Manager*.

*BlockInhibited*, *BlockWeakInhibited*, *DelayInhibited* and
*NCurrentInhibitors* emit *PropertiesChanged* as a lock is taken or let
go (since 4.15.0; they changed without notice before). *LidClosed*
emits it while the button watcher runs, that is with a lid action
configured, and then reports what the lid switch said; otherwise it
reads */proc/acpi* and is annotated as changing without notice.

A session's *Audit* is its leader's kernel audit session, read from
*/proc/LEADER/sessionid* when the session is made, as systemd reads it
(since 4.15.0; it was always 0 before); 0 when the leader is in none
(the kernel's 4294967295), when the file cannot be read or is not a
plain number, and inside a container, whose audit session would be the
host's. The */run/systemd/sessions* record carries it as *AUDIT=* and
the Varlink *runtime* as *Audit*, both left out for 0. systemd sends
4294967295 on D-Bus for none; 0 is kept here, as before, and is no
valid audit session either. Session ids stay *c<N>*: systemd names a
session after its audit session where there is one, but the stale-scope
reaper here removes only cgroups named as this daemon names them.

Sessions, users and seats
:   *CreateSession*, *CreateSessionWithPIDFD*, *ReleaseSession*, *ActivateSession*,
    *ActivateSessionOnSeat*, *LockSession*, *UnlockSession*,
    *LockSessions*, *UnlockSessions*, *KillSession*, *KillUser*,
    *TerminateSession*, *TerminateUser*, *TerminateSeat*,
    *SetUserLinger*, *GetSession*, *GetSessionByPID*, *GetUser*,
    *GetUserByPID*, *GetSeat*, *ListSessions*, *ListSessionsEx* (since
    4.6.0, with each session's class, TTY and idleness), *ListUsers*,
    *ListSeats*.

Power and sleep
:   *PowerOff*, *Reboot*, *Halt*, *Suspend*, *Hibernate*,
    *HybridSleep*, *SuspendThenHibernate*, each with a
    *...WithFlags* variant, and the matching *Can...* queries that
    desktops use to decide whether to grey out a menu entry.

    *SendPrepareForSleep(active)* (since 4.14.0), elogind's: emits
    *PrepareForSleep(active)* for a sleep performed by someone else,
    so lockers lock before it and clients resume after. The signal only,
    as in elogind: no inhibitor is consulted and *PreparingForSleep* is
    left alone. Root's alone, as elogind's (its method is not marked
    unprivileged), and not opened by the bus policy; a forged
    *PrepareForSleep(true)* would make every locker lock.

Reboot into firmware setup (since 4.6.0)
:   *CanRebootToFirmwareSetup*, *SetRebootToFirmwareSetup*, and the
    *RebootToFirmwareSetup* property: the
    *EFI_OS_INDICATIONS_BOOT_TO_FW_UI* bit of the *OsIndications* EFI
    variable, which the firmware reads and clears on the next boot. The
    query answers *na* where *OsIndicationsSupported* lacks the bit or
    the machine did not boot through EFI. Setting it is polkit's
    *org.freedesktop.login1.set-reboot-to-firmware-setup* (default: the
    user of the active local session, or an administrator), and without
    polkitd that default applied here. Only that bit is changed, and
    nothing is written when it is already as asked.

Reboot into the boot loader's menu or an entry (since 4.6.0)
:   *CanRebootToBootLoaderMenu*, *SetRebootToBootLoaderMenu*,
    *CanRebootToBootLoaderEntry*, *SetRebootToBootLoaderEntry*, and the
    *RebootToBootLoaderMenu*, *RebootToBootLoaderEntry* and
    *BootLoaderEntries* properties: systemd-boot's one-shot EFI variables
    *LoaderConfigTimeoutOneShot* and *LoaderEntryOneShot*, and the
    entries it published in *LoaderEntries*. The queries answer *na*
    unless the boot loader announced support in *LoaderFeatures*, which
    GRUB does not. An entry must be one the boot loader listed. polkit's
    *set-reboot-to-boot-loader-menu* and *-entry* (default: the user of
    the active local session, or an administrator), applied built in
    without polkitd.

Reboot parameter (since 4.6.0)
:   *CanRebootParameter*, *SetRebootParameter* and the *RebootParameter*
    property: an argument for the next reboot, handed to the kernel with
    *LINUX_REBOOT_CMD_RESTART2* for a boot loader or firmware that reads
    one. It is kept where systemd keeps it, */run/systemd/reboot-param*,
    which PID 1 reads at the start of a reboot; a service's
    **reboot-argument** wins over it. "" clears it. polkit's
    *org.freedesktop.login1.set-reboot-parameter*, an administrator's by
    default, so root's without polkitd.

Scheduled shutdown (since 4.6.0)
:   *ScheduleShutdown*, *CancelScheduledShutdown*, *SetWallMessage*, and
    the *ScheduledShutdown* property. See **SCHEDULED SHUTDOWN**.

Inhibitors
:   *Inhibit*, *ListInhibitors*.

Session cgroup layout (since 4.14.0)
:   The read-only *SessionCgroupPrefix* property, elogind's: the cgroup,
    relative to the cgroupfs root, under which sessions are made. It is
    *""*: sessions are at the root (see **SessionCgroupPrefix**= under
    **CONFIGURATION**). A libelogind that reads it strips it from a
    process's cgroup before taking the session id.

The caller's own objects:
*/org/freedesktop/login1/session/self* and *session/auto* stand for
the caller's session (*auto*: or else its user's display session),
*/org/freedesktop/login1/user/self* for the user of the caller's
session, and *seat/self* and *seat/auto* for the seat of the session
*self* or *auto* names, as in systemd, whose **loginctl user-status**
without an argument reads *user/self*. Each resolves on every call,
answers the methods and properties of the object it stands for, with
that object's checks, and emits no signals. For a caller in no session
*user/self* is the user the bus daemon says it runs as, if that user is
logged in or lingers — a lingering user's service manager, which
systemd finds by its cgroup — as *GetUserByPID(0)* falls back to the
caller's uid; otherwise *NoUserForPID*. *seat/self* and *seat/auto*
answer such a caller *NoSessionForPID*, and one whose session has no
seat *NoSuchSeat*. *GetUser* and *SetUserLinger* with *UID_INVALID*
(4294967295) take the caller's user the same way as *user/self*.

The daemon answers *Introspect* on the manager path. That is not
optional politeness: the XFCE session, gvfs and the portals probe it
before calling anything, and treat a missing response as the daemon
being absent, which drops them into degraded modes with broken menus
and no power controls.

## What differs from elogind

Errors have the names systemd and elogind give them (since 4.24.0; an
unknown object was *UnknownInterface*, and an unknown or read-only
property had a name of its own), *CreateSession* fills in an empty type
and class as they do, *UserNew* comes before the user's first
*SessionNew*, and a user's *Slice* is the unit name. *ReloadConfig* is
elogind's name for *Reload*. What stays different:

- *AttachDevice* and *FlushDevices* do not exist, so elogind's **loginctl
  attach** and **flush-devices** fail: there is one seat, *seat0*.
- The runtime directory of a user stays after the last logout; elogind
  removes it.
- A restarted daemon does not announce the seats, users and sessions it
  finds with *SeatNew*, *UserNew* and *SessionNew* again.
- *Suspend* and the other sleep methods are answered after the wake, not
  at once.
- A session ends with its leader. elogind keeps it until the descriptor
  *CreateSession* returned is closed.
- root may release any session by its id.
- A session's *Scope* is the path of its cgroup; it is empty in elogind,
  and a unit name in systemd.
- *Inhibit* knows *block-weak*, and a *block* lock holds root back too,
  as in systemd 257.

## A bus daemon that stops reading

Since 4.11.0 signals (*SessionNew*, *UserRemoved*, *PropertiesChanged*,
*PrepareForSleep* and the rest) are queued and written by one sender, in
the order they happened; a login, a logout or a VT switch does not wait
for them to be written. While the bus daemon is not reading (stopped,
hung, swamped) the queue holds 1024 of them on top of what the kernel
buffers for the socket, and the rest are dropped and counted: the daemon
logs once when it starts dropping and once, with the count, when the bus
reads again. A client that missed signals sees the current state with
*GetAll* or a *List...* call. Before 4.11.0 the first signal that no
longer fit in the socket held every session operation until the bus
daemon read again, the Varlink ones included.

A method's reply no longer comes after the signals it caused: the reply
to *SetLockedHint*, *Lock*, a property *Set* or *CreateSession* is
usually written before the *PropertiesChanged*, *Lock* or *SessionNew*
that follows from it, where 4.10.0 and before, and systemd-logind, write the signal
first. A client that needs the new state right after the reply reads
the property, or waits for the signal; one that adds its match only
after the reply may miss the signal.

A bus daemon stops reading a sender for more than being stopped: one
client that subscribes to every signal (a match any connection may add)
and never reads makes dbus-daemon keep a copy of each for it, charged to
the sender, and once the sender's *max_incoming_bytes* is used up it reads
from it no more, so signals are dropped for every client. Some may not
be: *Lock* and *Unlock* of a session, *PrepareForSleep*, and
*PrepareForShutdown* with *PrepareForShutdownWithMetadata*, together with
the *PropertiesChanged* for *PreparingForSleep* and *PreparingForShutdown*
that mirror them, are never dropped. They wait on a lane of their own and
are written before the ordinary queue, so they may arrive ahead of
signals sent before them. The lane keeps, for each session's lock state
and for sleep and shutdown, the last two changes not yet written, and a
repeat of the latest state replaces it: a locker that missed a whole
sleep still sees its *PrepareForSleep(true)* and *(false)*, and of a
*Lock* followed by an *Unlock* it sees both. A session's pending *Lock*
or *Unlock* is forgotten when the session ends. *SessionRemoved* and
*UserRemoved* stay in the ordinary queue: losing one leaves a client's
list stale, as losing *SessionNew* does, until it lists again, and they
come at the rate sessions end, which the lane's per-state bound could not
hold.

A suspend, hibernate or shutdown waits for *PrepareForSleep(true)* or
*PrepareForShutdown(true)* to be written to the bus socket before it
proceeds, at most *InhibitDelayMaxSec* and at least a quarter of a
second, so a delay of 0 still tells lockers before the machine sleeps;
the wait counts against that delay together with the delay inhibitors'.
When the bus has not read it by
then, the daemon logs "PrepareForSleep was not written to the bus within
...; proceeding" and goes on, as a delay lock held too long does not hold
the machine up either. On *SIGTERM* the daemon writes what is still
queued before it closes its connection, if the bus reads it in time.

Before that, since 4.21.0, it answers the calls it has read: every
Varlink call, and *CreateSession*, *CreateSessionWithPIDFD* and
*ReleaseSession* on the bus, for at most one second together, and a
Varlink peer has half a second to take its answer. A session made then is
in the records, and the next daemon finds it. The Varlink socket is closed
first. A call sent there and not yet read gets *ECONNRESET*, so its sender
knows that it was not carried out and can be made again; end of file means
that it was read. Once the signals are written the bus name is released,
and calls still in progress get the time that is left. All of it takes two
seconds at most, and no time with no call in progress and a bus that
reads.

What is lost is a call that was read and is still not answered 1.75
seconds after the signal, the last quarter being for closing the
connection. Sessions are made one at a time, so this takes a hundred
logins or more at the same moment, or one that hangs. Such a login fails
and has to be made again; a session that was made for it all the same ends
with its leader, and the next daemon sees to that. A session made in the
last part of the stop is not announced with *SessionNew*. On a host where
so many log in at once, restart the daemon at a quiet time.

## Who may call what

Since 3.15.0 each call is checked against the caller's uid, with the
rules systemd-logind applies when built without polkit: a call is allowed
from root, or from the user it is about, and refused with
*org.freedesktop.DBus.Error.AccessDenied* otherwise. Until then nothing was
checked, and the D-Bus policy was the only barrier. The VT switches, and
since 4.5.0 the power and sleep calls, ask polkitd as well.

Root only
:   *CreateSession* and *CreateSessionWithPIDFD*, and writing the
    manager's properties (*WallMessage* and *EnableWallMessages*; a
    *WallMessage* longer than 4096 bytes or holding a control character
    other than newline and tab is refused since 4.15.0, as systemd
    refuses it).

Root, or whom polkit allows (since 4.15.0; root only before)
:   *SetWallMessage*, on *org.freedesktop.login1.set-wall-message*, whose
    default is *auth_admin_keep*: without polkitd, root only. A call that
    changes nothing succeeds without asking, and the message is checked
    first as the property's is.

Root, or whom polkit allows (since 4.6.0)
:   *LockSessions* and *UnlockSessions* (polkit's
    *org.freedesktop.login1.lock-sessions*), *TerminateSeat* and the
    seat's *Terminate* (*manage*), and *SetUserLinger*: *set-self-linger*
    for the caller's own uid, which polkit's default allows, and
    *set-user-linger* for another's. Without polkitd, root only.

*Inhibit*, by the lock asked for (since 3.21.2; root only before)
:   Root may take any lock. For anyone else polkitd is asked, since
    4.15.0, about each class the lock names, on the action systemd-logind
    asks about: *org.freedesktop.login1.inhibit-block-shutdown* or
    *inhibit-delay-shutdown*, *inhibit-block-sleep* or
    *inhibit-delay-sleep* (a *block-weak* lock is a *block* one here),
    *inhibit-block-idle*, and *inhibit-handle-power-key* and the other
    *handle-\** keys; a lock is refused if any of them is. An agent may
    prompt when the call's header allows interactive authorization; with
    no prompt allowed, or no agent to show it, a refusal it could have
    turned round answers
    *org.freedesktop.DBus.Error.InteractiveAuthorizationRequired*.
    Before 4.15.0 the defaults below were applied without asking, so a
    site's rule for these actions had no effect. A lock that names no
    class (*what* empty, or only colons) is refused with
    *org.freedesktop.DBus.Error.InvalidArgs*, as systemd refuses it
    (since 4.15.0; it was granted to anyone before).

    When polkitd is not on the bus (not installed, not running),
    polkit's defaults decide, built in. Any other failure — an error from
    polkitd, among them an action it does not know (the policy file
    above not installed), or no answer within 25 seconds, sd-bus's
    timeout for any call — refuses the lock, as systemd does (since
    4.15.0).
    A *delay* lock on *shutdown* or *sleep*, and a *block* lock on
    *idle*, are open to anyone: a delay lock only buys its holder the
    inhibit delay before the action goes ahead. A *block* lock on
    *shutdown* or *sleep*, and any lock on a *handle-\** key, needs the
    caller's process to be in a local session of its own, in the
    foreground or not. A lock naming several classes needs what the
    strictest of them needs. At most **InhibitorsMax**= locks (default
    8192, see **CONFIGURATION**) are held at once; past that the call
    fails with *org.freedesktop.DBus.Error.LimitsExceeded*. A user's block lock
    refuses other users' power calls, never root's.

Root, or whom polkit allows (since 4.5.0)
:   *PowerOff*, *Reboot*, *Halt*, *Suspend*, *Hibernate*, *HybridSleep*,
    *SuspendThenHibernate* and *Sleep*, with their *...WithFlags*
    variants, and *ScheduleShutdown* and *CancelScheduledShutdown* for
    the shutdown they schedule or cancel. Root may always. For anyone
    else polkitd decides, on the
    actions systemd-logind asks about: *org.freedesktop.login1.power-off*,
    *reboot*, *halt*, *suspend* or *hibernate* (which hybrid sleep and
    suspend-then-hibernate use too), its *-multiple-sessions* form when
    another user has a session (a greeter or a lock screen does not
    count), and its *-ignore-inhibit* form when a *block* inhibitor
    covers the call. A rule an administrator writes for these actions
    therefore applies here as under systemd-logind. The *interactive*
    argument, or *SD_LOGIND_INTERACTIVE* (bit 63) in the flags, lets an
    authentication agent ask for a password; without it, or with no agent
    there, a refusal an agent could have turned round answers
    *org.freedesktop.DBus.Error.InteractiveAuthorizationRequired*, and a
    refused override of a block lock
    *org.freedesktop.login1.BlockedByInhibitorLock*.

    When polkitd is not on the bus (not installed, not running), the
    daemon applies polkit's defaults itself. Since 4.15.0 any other
    failure — an error from polkitd, among them an action it does not
    know (the policy file above not installed), or no answer within 25
    seconds — refuses the call and makes the *Can\** answer *no*, as
    systemd's polkit check does; before, those fell back too. Without
    polkitd the daemon decides
    as it did before 4.5.0: the user of the active local session may make
    every call but *Halt*, whoever else is logged in, unless a *block*
    inhibitor covers it. "Active local session" is judged on the session
    of the calling process: it must belong to the caller's uid, have a
    seat, not be remote, and be the foreground session of its seat, which
    needs the foreground VT to be known. Anything that cannot be
    established is a refusal. When a user is allowed, a line naming the
    uid is written to standard error.

The session's owner, or root
:   *LockSession*, *UnlockSession*, *KillSession*, *TerminateSession* and
    their session-object forms — and since 4.6.0 whom polkit allows, on
    *lock-sessions* for the first two and *manage* for the others —,
    *SetIdleHint*, *SetLockedHint*,
    *SetBrightness* (on the seat's foreground session only), and
    *TakeControl* (only root may force it).
    Since 4.22.0 a session with no lock screen of its own (*CanLock* is
    false: a greeter, a background session) answers *NotSupported* to
    *LockSession* and *UnlockSession*, and *LockSessions* passes it over.

The user's own uid, or root
:   *KillUser*, *TerminateUser*, and the user object's *Kill* and
    *Terminate*; since 4.6.0 also whom polkit allows on *manage*.

A kill call naming a signal the kernel does not have (0, a negative
number, or one past 64) is refused with *InvalidArgs* ("Invalid signal
N"), as in systemd; it used to answer success having signalled
nobody.

polkit is asked these with systemd's details — *session*, *uid*,
*username*, *seat* and *verb* (*lock*, *unlock*, *terminate*, *kill*,
*enable*, *disable*) — and *seat* for *chvt*, so a site rule can tell the
calls apart: let a helpdesk group terminate sessions but not unlock them,
for example. The defaults (*auth_admin_keep*) allow no one root and the
owner could not already.

Whether an authentication agent may ask for a password is the caller's to
say, with the *ALLOW_INTERACTIVE_AUTHORIZATION* flag in the header of the
call. Since 4.23.0 it counts for every call polkit is asked about, as in
systemd: the calls on sessions, users and seats, the VT switches,
*ScheduleShutdown*, *CancelScheduledShutdown* and the *SetReboot...* calls
too, and beside the *interactive* argument of those that have one. Without
it there is no prompt, and a refusal an agent could have turned round
answers *org.freedesktop.DBus.Error.InteractiveAuthorizationRequired*; so it
does with it when the caller has no agent, over ssh for one. A prompt that is
dismissed is *AccessDenied*. What
the answer was about is looked at again when it comes: a session or user
that has gone meanwhile is refused as not there, and a scheduled shutdown
replaced by one of another type is asked about anew. The *Can...* calls
never prompt. At most 4 prompts of one user, and 32 of all users, wait for an
answer at a time, and at most 32 calls of one user for polkit's word without
one; at the limit an action is refused with
*org.freedesktop.DBus.Error.LimitsExceeded*, and a *Can...* call answers
*no*. Polkit has 25 seconds for its word without a prompt, the wait for a turn
included. A prompt is given up on, and taken back, after 25 seconds more.

The session's controller only
:   *TakeDevice*, *ReleaseDevice*, *PauseDeviceComplete*, *ReleaseControl*:
    the bus name that called *TakeControl*, not root nor the owner's other
    processes.

Root, the user of the seat's active local session, or whom polkit allows (since 4.0.3)
:   The VT switches: *ActivateSession*, *ActivateSessionOnSeat*, the
    session's *Activate*, and the seat's *ActivateSession*, *SwitchTo*,
    *SwitchToNext* and *SwitchToPrevious*. Anyone else is asked of
    polkitd as *org.freedesktop.login1.chvt*; without an answer the
    switch is refused. *SwitchToNext* and *SwitchToPrevious* step to the
    seat's next or previous session by VT number, wrapping round (since
    4.6.0; they did nothing before). *SwitchTo* refuses VT 0, before
    the caller is checked, and VT 64 and up with *InvalidArgs*
    ("Invalid virtual terminal"), as systemd does; they came back
    *Failed* with the kernel's error before.
    *ActivateSessionOnSeat* and the seat's *ActivateSession* refuse a
    session of another seat with *org.freedesktop.login1.SessionNotOnSeat*;
    an empty seat name is the seat of the caller's session (since 4.23.0).

Anyone
:   Every query.

*ReleaseSession* is allowed from inside the session it names, or from root.
The power and lid keys are not calls and are not affected.

The *Can...* queries are open to anyone, but they answer for the caller,
as systemd-logind's do: *yes* only where the matching call would be
allowed, *no* where it would be refused, and *na* where the machine cannot
do it at all, whoever asks. A desktop therefore hides or greys out Power
Off for a user it would refuse, instead of offering a button that answers
*AccessDenied*. When polkitd answers (since 4.5.0) they also say
*challenge* where an agent would ask for a password, and with a *block*
inhibitor held *inhibited*, *inhibitor-blocked* or
*challenge-inhibitor-blocked*, computed as systemd 262 does.

# LOG LEVEL

Since 4.25.0 what **\-\-debug** logs can be turned on and off while the
daemon runs, through systemd's *org.freedesktop.LogControl1* on object
*/org/freedesktop/LogControl1*:

    dbus-send --system --print-reply --dest=org.freedesktop.login1 \
        /org/freedesktop/LogControl1 org.freedesktop.DBus.Properties.Set \
        string:org.freedesktop.LogControl1 string:LogLevel \
        variant:string:debug

*LogLevel* is *info* or *debug*; syslog's other levels are refused with
*NotSupported*. *LogTarget* is always *console*, that is stderr: the
lines go where the service that runs the daemon sends its output, or to
*/var/log/slinit-logind.log* if it was started with **\-\-debug**.
*SyslogIdentifier* is *slinit-logind*. Anyone may read them; only root
may set them. The level lasts until the daemon ends.

# VARLINK INTERFACE

Since 4.11.0 the daemon also serves systemd's Varlink interface
*io.systemd.Login* — session registration and the four List calls — on
*/run/systemd/io.systemd.Login* (mode 0666, as systemd-logind's). pam_systemd
registers a session there first and falls back to D-Bus only when it
cannot connect, and pam_slinit.so does the same. A login that goes this
way has no dbus-daemon in its path, so a bus daemon that hangs no longer
holds up *pam_open_session*. systemd 262's own *pam_systemd.so* was run
against it (2026-12-01, in a user and mount namespace): it registered
and released its sessions over Varlink alone, with no call on the bus,
for root's and a user's console, remote and *ExtraDeviceAccess* logins.
It does so without */run/systemd/system*, which this daemon does not
create (see **What it is not**): *pam_systemd.so* does not ask
**sd_booted**(3), and the same test without that directory registered
the same sessions.
One difference remains: systemd-logind keeps a released session listed
as *closing* for 20 seconds and until its scope is empty, this daemon
ends it at once (over D-Bus as well). The socket is not served in **--user** mode;
a stale one is replaced at start, and it is removed on a clean exit. A
socket that still accepts belongs to another instance and is left
alone: a second daemon started by hand serves no Varlink rather than
cutting the running one off.
*/run/systemd* is made if missing; the daemon serves nothing there unless
it is a real directory (not a symlink) of root's that group and others
cannot write, and replaces only a socket at the socket's path, never a
symlink or a file. The mode is set on the socket itself, not through a
link.

The protocol is Varlink's: each message one JSON object followed by a NUL
byte. One that breaks the protocol (not JSON, an unknown field, two of
*oneway*, *more* and *upgrade*) or stalls is disconnected. Since 4.11.0
the limits are:

- A connection from anyone but root gets a small send buffer (16 KiB),
  so a long List reply it does not read holds little kernel memory.
- A message from root is at most 64 KiB, one from anyone else 4 KiB
  (all they may call is small), with at most 512 object members and
  array elements in all, nested at most 16 deep; anything larger is not
  read and the connection is closed. The largest call pam_slinit.so
  makes (64 *ExtraDeviceAccess* IDs and long PAM items) is a fraction of
  that. A peer has 30 seconds to send each message, and the replies to a
  call that are not read in 10 seconds (all of a List stream together)
  end the connection.
- A List call's replies are built in memory, at most four at a time
  across all connections, without the session lock, and only then
  written. Replies built for peers other than root and not yet written
  are held to 32 MiB in all; a List stream that would go over gets
  *io.systemd.System* *ENOBUFS*. A *oneway* List call is not run.
- At most a quarter of the daemon's *RLIMIT_NOFILE* connections are open
  at once, never more than 4096 (sd-varlink's default). The Go runtime
  raises the soft limit to the hard one at start, so it is the hard
  limit that counts: 1024 connections under the kernel's default of
  4096, the ceiling from 16384 up. A sixteenth of
  those (at least 4) are kept for root, so *CreateSession* from PAM
  still gets in when users hold the rest. An unprivileged uid may hold 16
  at once; the total holds however many uids a user has (a subordinate
  uid range). A connection over a limit is closed unanswered, as
  sd-varlink closes it, and the refusal is logged at most once every 10
  seconds, as is a failing *accept*.
- A method name or parameter a peer sent is quoted and cut short in the
  debug log.

*io.systemd.Login.CreateSession*
:   Root only (the peer's uid by *SO_PEERCRED*); anyone else gets
    *org.varlink.service.PermissionDenied*, before the parameters are
    looked at. Parameters as systemd's: *UID*, *Type* and *Class*
    mandatory; *PID*, *Service*, *Desktop*, *Seat*, *VTNr*, *TTY*,
    *Display*, *Remote*, *RemoteUser*, *RemoteHost* and
    *ExtraDeviceAccess* optional. Enum values are spelled the Varlink way,
    with underscores (*user_early*, *background_light*, *lock_screen*).
    *PID* is a ProcessId — a number, or *{"pid", "pidfdId", "bootId"}* —
    or absent for the caller. The leader is pinned with a pidfd; a
    *pidfdId* that is not that pidfd's inode, or a *bootId* that is not
    this boot's, refuses the call. *Remote* defaults to true when
    *RemoteUser* or *RemoteHost* is given. The session is then made
    exactly as by D-Bus *CreateSessionWithPIDFD*, with the same checks.
    A leader that has exited by the time the session is made ends it
    again, and the call fails with *io.systemd.System* *ESRCH*: its pid
    may by then name another process.
    The reply has *Id*, *RuntimePath*, *UID*, *Seat* (if any), *VTNr* (if
    not 0), *Type* and *Class*.

*io.systemd.Login.ReleaseSession*
:   Only from a process inside the session it names (by cgroup, or as
    its leader), root or not, as in systemd; *Id* absent or *self* means
    the caller's session. The leader lookup is not made for an
    unprivileged peer whose user has no session.

*io.systemd.Login.ListSessions*, *ListUsers*, *ListSeats*, *ListInhibitors*
:   Since 4.11.0, as systemd's (**varlinkctl call --more
    /run/systemd/io.systemd.Login io.systemd.Login.ListSessions {}**).
    Anyone may call them, and nothing is hidden from a peer that is not
    root, as in systemd: the same facts are on the bus and in
    */run/systemd/sessions*. Each reply is *{context, runtime}* with
    systemd's fields and enum spellings (*user_early*, *block_weak*,
    *handle_lid_switch*). With a filter — *ListSessions* *Id* (*self*
    and *auto* name the caller's session) and/or *PID*, *ListUsers*
    *UID* and/or *PID*, *ListSeats* *Id* (*self*, *auto*) — the call
    answers the one match, with *more* or without, or
    *io.systemd.Login.NoSuchSession*, *NoSuchUser* or *NoSuchSeat*; two
    filters that name different objects are no match. Without a filter
    the whole list is streamed and the call needs *more*
    (*org.varlink.service.ExpectedMore* otherwise): every reply but the
    last carries *continues*, and an empty list is a single empty reply.
    *ListInhibitors* takes no parameters and always needs *more*.
    A session's *State* is *active* or *online*; a seat's *CanTTY* and *CanGraphical* are as on D-Bus (**What a seat
    can do**); and
    *ListUsers* by *PID* finds the user through the process's session,
    or, for a process in none, by its own uid when that user is logged
    in, as D-Bus *GetUserByPID* does; systemd asks the cgroup's owner.

*io.systemd.Shutdown.PowerOff*, *Reboot*, *Halt*, *KExec*, *SoftReboot*
:   Since 4.15.0, as systemd's (**varlinkctl call
    /run/systemd/io.systemd.Login io.systemd.Shutdown.PowerOff {}**),
    with *skipInhibitors* and *allowInteractiveAuthentication*. They
    are decided as **PowerOffWithFlags** and the rest are on D-Bus: the
    same inhibitor checks, the same polkit actions, the same refusal
    when polkitd fails. **Root only**, unlike systemd: systemd asks
    polkitd about a Varlink peer as a process, and this daemon asks it
    about bus names alone, so a peer that is not root gets
    *org.varlink.service.PermissionDenied* rather than a decision
    polkitd did not make. A block lock answers
    *io.systemd.Shutdown.BlockedByInhibitor* with its *who* and *why*
    (*skipInhibitors* passes over it, as *SD_LOGIND_SKIP_INHIBITORS*;
    a *block-weak* lock does not stop root); a shutdown or sleep
    already under way, *io.systemd.Shutdown.AlreadyInProgress*.
    As systemd-logind-varlink.socket's *Symlinks=* does,
    */run/systemd/io.systemd.Shutdown* is made a symlink to the socket,
    so clients of that path reach the daemon; only where nothing else
    is, or a symlink to the socket already is, and it is removed on exit
    only if it still points there. The unit's other two links, in
    */run/varlink/registry*, are not made: nothing in slinit manages
    that directory.

*io.systemd.service.Ping*, *GetEnvironment*
:   Since 4.15.0. *Ping* is anyone's; *GetEnvironment*, the daemon's
    environment, root's alone, as systemd's. *Reload* answers
    *org.varlink.service.MethodNotImplemented*.

*io.systemd.service.GetLogLevel*, *SetLogLevel*
:   Since 4.25.0; they answered *MethodNotImplemented* before. The level
    of **LOG LEVEL** by its syslog number, 6 (info) or 7 (debug); any
    other is refused with *io.systemd.OperationNotSupported*. Reading it
    is anyone's, setting it root's alone, as systemd's.

*org.varlink.service.GetInfo*, *GetInterfaceDescription*
:   So **varlinkctl info** and **varlinkctl introspect** work. The
    description lists *io.systemd.Login*, all of it implemented, and
    since 4.15.0 *io.systemd.Shutdown* and *io.systemd.service*.

Errors
:   *org.varlink.service.InvalidParameter* naming the parameter (also for
    D-Bus *InvalidArgs* — a bad UID, type, class, desktop, seat, TTY or
    VT); *io.systemd.Login.AlreadySessionMember* for a leader already in a
    session, which pam_systemd and pam_slinit.so take as nothing to open;
    *io.systemd.Login.VirtualTerminalAlreadyTaken*;
    *io.systemd.Login.TooManySessions* past **SessionsMax**=;
    *io.systemd.Login.NoSuchSeat*; *io.systemd.Login.NoSuchSession*;
    *io.systemd.Login.NoSessionPIDFD* when the caller cannot be pinned;
    *io.systemd.Login.UnitAllocationFailed* when the session's cgroup
    cannot be made; *io.systemd.System* with an *errno* otherwise. A call
    to *CreateSession* or *ReleaseSession* marked *more* is answered once,
    as systemd answers it for these methods; *upgrade* is refused with
    *io.systemd.OperationNotSupported*.

ExtraDeviceAccess
:   The IDs from *XDG_SESSION_EXTRA_DEVICE_ACCESS*: each names the devices
    udev tags *xaccess-ID*, as in systemd (*render*, *accel*,
    *debug-appliance*), not device paths. An ID must be letters, digits,
    *-*, *_* and *.*, at most 64 of them; a path such as */dev/sda* is
    refused, since the variable can come from the user's own environment
    on a lax PAM stack. The IDs are stored in the session record, shown as
    the session's *ExtraDeviceAccess* property, and written to
    */run/systemd/sessions/*<id> as *EXTRA_DEVICE_ACCESS=*, as systemd
    writes it. Since 4.11.0 they are acted on: the session's user gets
    read and write on the devices tagged *xaccess-ID* while the session
    lasts; see **Extra device access** under **DEVICE ACCESS**. D-Bus
    *CreateSession* and *CreateSessionWithPIDFD* have no argument for
    them, in systemd as here.

# EXIT STATUS

Exits non-zero if the state directories cannot be created, the system
bus cannot be reached, the objects cannot be exported, or the bus name
cannot be claimed. The last of these usually means elogind's daemon is
still running and holding *org.freedesktop.login1* with
*AllowReplacement=false*; stop it first.

# SEE ALSO

**slinit**(8), **slinitctl**(8), **slinit-service**(5),
**slinit-loginctl**(1)

*org.freedesktop.login1* is defined by systemd; **logind**(8) and
**org.freedesktop.login1**(5) from that project are the reference.

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
