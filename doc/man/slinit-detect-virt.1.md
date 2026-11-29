% SLINIT-DETECT-VIRT(1) slinit | Sunlight Linux
% Ionut Nechita
% 2026-11-29

# NAME

slinit-detect-virt - detect execution in a virtualized environment
(systemd-detect-virt compatible)

# SYNOPSIS

**slinit-detect-virt** [*OPTIONS*]

# DESCRIPTION

**slinit-detect-virt** prints the virtualization the system runs in,
by the ids **systemd-detect-virt**(1) prints, such as **kvm**,
**qemu**, **vmware**, **microsoft**, **docker**, **podman**, **lxc** or
**systemd-nspawn**, and **none** on bare metal (since 4.6.0). Scripts
and packages that ask systemd-detect-virt get the same answer from it
on a system without systemd.

A container is looked for first, then a VM, as systemd does. The
detection is the one **condition-virtualization** uses (see
**slinit-service**(5)), so a script and a service condition never
disagree. Besides systemd's ids it can print **kubernetes**, which
slinit finds in PID 1's cgroup, and a *$container* value it does not
know is printed as it is rather than as **container-other**.

# OPTIONS

**-c**, **--container**
:   Detect only a container.

**-v**, **--vm**
:   Detect only a VM. Inside a container this names the hypervisor
    below it.

**-r**, **--chroot**
:   Exit 0 when running in a chroot (the root directory is not PID
    1's), 1 otherwise; nothing is printed. Reading PID 1's root takes
    root. *$SYSTEMD_IGNORE_CHROOT* set true answers no.

**--private-users**
:   Exit 0 when running in a user namespace other than the initial
    one, 1 otherwise; nothing is printed.

**-q**, **--quiet**
:   Print nothing; the exit status answers.

**--list**
:   Print every id that can be printed, **none** first.

**-h**, **--help**, **--version**

# EXIT STATUS

0 when virtualization (or, with **-r** or **--private-users**, a chroot
or a user namespace) is detected, 1 when it is not, when **-r** cannot
tell, or for an invalid argument.

# SEE ALSO

**slinit-service**(5), **systemd-detect-virt**(1)
