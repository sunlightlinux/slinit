% SLINIT-CAT 1 "2026-11-29" "slinit" "Sunlight Linux"

# NAME

slinit-cat - connect a command's output to the journal
(systemd-cat compatible)

# SYNOPSIS

**slinit-cat** [*OPTIONS*] [*COMMAND* [*ARG*...]]

# DESCRIPTION

**slinit-cat** runs *COMMAND* with its standard output and standard
error connected to the log, or without a *COMMAND* logs its own standard
input, one message per line (since 4.6.0). It is the counterpart of
**systemd-cat**(1) on a system without systemd.

```
slinit-cat -t backup rsync -a /home /mnt/backup
echo "disk swapped" | slinit-cat -t ops -p warning
slinit-journalctl -t ops
```

The messages go to */dev/log*, which **slinit**(8) serves into the
journal, or a syslog daemon where one owns the socket. That is the way
into slinit's journal a client has, and it differs from systemd-cat's
stream connection in two ways. The journal records **slinit-cat** as the
sender (*_PID*, *_COMM*), not *COMMAND*, which systemd-cat replaces
itself with; the identifier names *COMMAND*. And */dev/log* limits how
many messages a user may send (200 every 10 seconds, 1000 for root) and
keeps 8 KiB of a message from a user other than root; a longer line is
sent as several messages.

When the command exits, **slinit-cat** waits until nothing holds its
output open any more, as a shell pipeline does, so a daemon the command
starts with that output keeps it running.

# OPTIONS

**-t**, **--identifier=***STRING*
:   The identifier of the messages, which **slinit-journalctl -t**
    selects on. The default is the name of *COMMAND*, or
    **slinit-cat** for standard input. It cannot contain whitespace;
    a blank in the name of *COMMAND* is written as *_*.

**-p**, **--priority=***PRIORITY*
:   The level of the lines from standard output (or standard input):
    **emerg**, **alert**, **crit**, **err**, **warning**, **notice**,
    **info** (the default), **debug**, or a number from 0 to 7.

**--stderr-priority=***PRIORITY*
:   The level of the lines *COMMAND* writes to standard error. The
    default is **--priority**, and then both share one pipe and keep
    their order; with a different level they do not.

**--level-prefix=***BOOL*
:   Whether a line starting with *<N>*, N from 0 to 7, sets its own
    level, as **sd-daemon**(3) describes. Default yes.

**-h**, **--help**, **--version**

# SIGNALS

**SIGTERM** and **SIGHUP** are passed on to *COMMAND*, and **SIGINT**
too unless **slinit-cat** runs in the foreground of a terminal, whose
Ctrl+C reaches *COMMAND* directly.

# EXIT STATUS

The exit status of *COMMAND*, or 128 plus the signal number when a
signal killed it. Without a *COMMAND*, 0. 1 when */dev/log* cannot be
reached, a message cannot be sent, *COMMAND* cannot be run, or an
argument is invalid.

# SEE ALSO

**slinit-journalctl**(8), **slinit**(8), **systemd-cat**(1),
**logger**(1)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
