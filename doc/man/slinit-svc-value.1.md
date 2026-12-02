% SLINIT-SVC-VALUE 1 "2026-07-21" "slinit" "Sunlight Linux"

# NAME

slinit-svc-value, service_get_value, service_set_value,
service_export, get_options, save_options -
per-service persistent key=value store (OpenRC-compatible)

# SYNOPSIS

*APPLET* *ARG*...

where *APPLET* is a symlink named after any of the supported OpenRC
applets (see **APPLETS** below), pointing at the **slinit-svc-value**
binary.

# DESCRIPTION

**slinit-svc-value** is a drop-in replacement for OpenRC's **value**
family: a per-service key=value store an init.d script can use to
persist state across separate **start()** and **stop()** invocations.
The canonical use is remembering runtime state — which cgroup
controllers were mounted, which pidfile the daemon wrote, which
config knob was active — so **stop()** can undo it precisely.

One binary dispatches every applet by inspecting **basename**
(**argv[0]**, with any **slinit-** prefix removed); installers ship a
symlink per applet. Invoked under its own name, the binary is not an
applet and exits with status 2.

Backing: one file per key at

    $RC_SVCDIR/options/$SVCNAME/$KEY

byte-for-byte compatible with OpenRC's librc layout. The **$RC_SVCDIR**
default is **/run/slinit**.

# APPLETS

**service_get_value** *KEY*
:   Read the value stored under *KEY* and print it to stdout with no
    trailing newline (matches OpenRC). Exit **0** on hit, **1** on
    miss.

**get_options** *KEY*
:   Legacy alias for **service_get_value**.

**service_set_value** *KEY* [*VALUE*]
:   Persist *VALUE* under *KEY*. If *VALUE* is omitted, the key is
    deleted; an explicit empty *VALUE* (**""**) is stored as an empty
    value, as in OpenRC.

**save_options** *KEY* [*VALUE*]
:   Legacy alias for **service_set_value**.

**service_export** *VAR*...
:   For each named environment variable, capture its current value
    into the store — but only if the key is not already present. A
    variable that is unset in the environment is reported to stderr
    and skipped. Idempotent: repeated calls with the same list are
    safe. Always exits **0** once given at least one name; a failed
    write is not reported.

# OPTIONS

**-h**, **--help**, **help**
:   As the first argument, under any applet name: print a usage summary
    and exit **0**.

**-V**, **--version**, **version**
:   As the first argument, under any applet name: print the version and
    exit **0**.

# ENVIRONMENT

**RC_SVCNAME** (or, when it is unset or empty,
**SLINIT_SERVICENAME**) — service the values belong to. Required; the
applet exits with code **2** when neither is set, or when the name
could leave the store: a leading **/**, a **\0**, or an empty, **.**
or **..** path element. Inner slashes (*net/eth0*, *mount@/dev/sda1*)
are kept as nested directories.

**RC_SVCDIR** — alternative runtime dir. Defaults to
**/run/slinit**.

# EXIT STATUS

- **0**: success.
- **1**: **service_get_value** could not find the key, a read or
  write failed, or the key is invalid (empty, containing **/** or
  **\0**, or **.** / **..**).
- **2**: bad usage — missing arguments, missing service name, or an
  unknown applet name.

# EXAMPLES

An init.d script that stores its pidfile path on start and reads it
back on stop:

```
start() {
    ... spawn daemon ...
    service_set_value pidfile "$PIDFILE"
}

stop() {
    pidfile=$(service_get_value pidfile) || pidfile=/run/default.pid
    kill "$(cat "$pidfile")"
    service_set_value pidfile   # no value → delete
}
```

Snapshot a set of environment variables into the store once at first
boot:

```
service_export DAEMON_UID DAEMON_GID LISTEN_PORT
```

# SEE ALSO

**value**(1) (OpenRC), **service**(1) (OpenRC),
**slinit-einfo**(8), **slinit**(8).

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
