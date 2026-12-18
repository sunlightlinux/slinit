% SLINIT-DETECT-VIRT 1 "2026-11-29" "slinit" "Sunlight Linux"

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

**--cvm** (since 4.6.0)
:   Detect only a confidential VM, and print its id: **sev**,
    **sev-es**, **sev-snp** (AMD SEV), **tdx** (Intel TDX), **protvirt**
    (s390x Secure Execution), **cca** (Arm CCA), or **none**. As
    systemd's: on x86-64 CPUID tells, with Hyper-V's isolation leaves
    for Azure's guests, and the SEV mode is read from
    */sys/devices/system/cpu/sev/sev_status* (Linux 7.4; since 4.22.0) or
    the SEV_STATUS register in */dev/cpu/0/msr* (root and the **msr**
    module). When the CPU says SEV but neither can be read, the answer is
    **sev**,
    never **none**: a confidential guest taken for an ordinary one would
    trust what the hypervisor hands it. The same detection answers
    **condition-security = cvm**.

**--list-cvm** (since 4.6.0)
:   Print every confidential VM id, **none** first.

**-h**, **--help**, **--version**

# EXIT STATUS

0 when virtualization (or, with **-r** or **--private-users**, a chroot
or a user namespace; with **--cvm**, a confidential VM) is detected, 1 when it is not, when **-r** cannot
tell, or for an invalid argument.

# SEE ALSO

**slinit-service**(5), **systemd-detect-virt**(1)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
