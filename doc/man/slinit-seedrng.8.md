% SLINIT-SEEDRNG 8 "2026-07-21" "slinit" "Sunlight Linux"

# NAME

slinit-seedrng - persist entropy across reboots via the SeedRNG protocol

# SYNOPSIS

**slinit-seedrng** [**\--seed-dir** *DIR*] [**\--skip-credit**] [**\--quiet**]

# DESCRIPTION

**slinit-seedrng** implements one cycle of the SeedRNG protocol (Jason
Donenfeld, upstream at *https://git.zx2c4.com/seedrng/*): it feeds any
on-disk seed files to the Linux kernel RNG via **RNDADDENTROPY**, then
writes a fresh seed for the next boot. The systemd equivalent is
**systemd-random-seed**(8); the OpenRC equivalent is the **seedrng**
init.d script.

Typical wiring on a slinit-managed system is to invoke it twice:

- **Early at boot**, before any user service starts, to hand persisted
  entropy to the kernel while the pool is still under-mixed.
- **At shutdown**, so a fresh seed derived from the (well-seeded)
  running pool is on disk for next boot.

Every invocation:

1. Opens the seed directory and refuses it (exit 1, nothing consumed
   or written) unless it is owned by the effective user and is not
   group- or world-writable. The check is an **fstat**(2) of the
   opened directory, not of the path.
2. Locks the seed directory (**flock(LOCK_EX)** on the dirfd) so two
   concurrent invocations cannot double-credit the same seed.
3. Consumes **seed.no-credit** (fed to the kernel *without* crediting).
4. Consumes **seed.credit** (fed to the kernel *with* crediting,
   unless **\--skip-credit** overrides).
5. Reads a fresh seed via **getrandom**(2) — **GRND_NONBLOCK** first;
   on **EAGAIN**/**ENOSYS** falls back to **GRND_INSECURE**, then to
   */dev/urandom*.
6. Mixes wallclock + boottime + prior state via SHA-256 and folds the
   digest into the trailing 32 bytes of the fresh seed.
7. Writes the fresh seed (mode 0400, fsynced, always a newly created
   file; any entry already at the name is removed first) as **seed.no-credit** first, then
   **renameat(2)**-s to **seed.credit** iff **getrandom(GRND_NONBLOCK)**
   returned real entropy. If the kernel pool was not yet initialised,
   the seed stays non-creditable — replaying it on the next boot must
   not falsely inflate the entropy estimate.

Consumed seed files are **unlinkat(2)**-ed with a **fsync(2)** of the
dir before the ioctl runs, so a crash between "read" and "credit"
cannot silently replay the same entropy on the next boot. A seed that
cannot be removed, as on a read-only file system, is fed without
crediting, and the run exits 1 (since 4.24.0; before, it was not used).

Seed files are opened with **O_NOFOLLOW** and **O_NONBLOCK**. A seed
name that is a symlink, FIFO, socket, device or anything else but a
regular file is unlinked and skipped (never read, never credited) and
the run exits 1. At most 512 bytes are read from a seed file; a longer
one is truncated to its first 512 bytes rather than discarded. No
write ever follows a symlink, so a link planted in the seed directory
cannot redirect the new seed to a file elsewhere.

# OPTIONS

**\--seed-dir** *DIR*
:   Directory holding seed files. Defaults to */var/lib/seedrng*
    (matches OpenRC + systemd conventions). Created if missing, with
    mode **0700**. An existing directory must be owned by the effective
    user and not be group- or world-writable, or the run is refused.

**\--skip-credit**
:   Do not claim entropy on the *incoming* seed, even if it was marked
    creditable. Use in environments where an attacker might have
    controlled the on-disk seed (image build, forensic recovery,
    factory reset).

**\--quiet**, **-q**
:   Suppress informational logging on stderr. Errors are always
    reported.

**\--version**
:   Print the binary version and exit.

# EXIT STATUS

**0**
:   All steps succeeded — old seeds consumed and credited (as
    requested), fresh seed persisted.

**1**
:   One or more steps failed. **slinit-seedrng** always tries to write
    a fresh seed even on partial failure; a non-zero exit signals that
    an operator should investigate (typical causes: filesystem
    read-only, **CAP_SYS_ADMIN** missing for the ioctl, no new random
    bytes could be read, an insecure seed directory, a seed name that
    was not a regular file). A new seed that is merely non-creditable,
    because the pool was not yet initialised, is not an error.

The program refuses to run as non-root (**RNDADDENTROPY** requires
**CAP_SYS_ADMIN**) and exits with status 1 immediately.

# FILES

*/var/lib/seedrng/seed.credit*
:   Present iff the last cycle wrote a creditable seed (i.e. the pool
    was initialised at that moment).

*/var/lib/seedrng/seed.no-credit*
:   Transient file: written first on every cycle, renamed to
    *seed.credit* if creditable. If **slinit-seedrng** crashes between
    write and rename the next boot will see this file and consume it
    without crediting — the safe default.

*/proc/sys/kernel/random/poolsize*
:   Read to size the new seed. Value clamped to **[32, 512]** bytes.

*/dev/urandom*
:   Target of the **RNDADDENTROPY** ioctl (yes, the ioctl target is
    */dev/urandom*, not */dev/random* — same underlying pool since
    Linux 5.6, and the historical device split does not matter for
    RNDADDENTROPY).

# INTEGRATION

Suggested service snippet (early boot):

```
# /etc/slinit.d/seedrng-early
type = scripted
command = /usr/bin/slinit-seedrng
before: boot
```

And at shutdown, via a shutdown-hook:

```
# /etc/slinit/shutdown-hook
#!/bin/sh
/usr/bin/slinit-seedrng --quiet
```

# SEE ALSO

**slinit**(8), **slinit-service**(5), **getrandom**(2),
**random**(4), **systemd-random-seed**(8)

# AUTHORS

Ported to Go for slinit by Ionut Nechita and contributors. Based on
Jason Donenfeld's SeedRNG (see upstream at
*https://git.zx2c4.com/seedrng/*) and OpenRC's C port. slinit is
licensed under Apache 2.0.
