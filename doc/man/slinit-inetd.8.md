% SLINIT-INETD 8 "2026-12-16" "slinit" "Sunlight Linux"

## NAME

slinit-inetd - accept helper that runs one instance of a program per
connection, with the connected socket on stdio (inetd `nowait`)

## SYNOPSIS

**slinit-inetd** [**\--max-concurrent** *N*] [**\--max-per-source** *N*]
[**\--per-source-ipv6-prefix** *LENGTH*] [**\--fds** *stdio*|*listen-fds*] [**\--quiet**] **\--**
*PROGRAM* [*ARGS*...]

## DESCRIPTION

**slinit-inetd** implements inetd's `nowait` mode, which is also
launchd's **InetdCompatibility** with *Wait* false and systemd's
**Accept=yes**. It takes the listening sockets **slinit**(8) passed it
through the **LISTEN_FDS** protocol, accepts each connection, and runs
one instance of *PROGRAM* per connection with the **connected** socket
on standard input, standard output and standard error.

Once *PROGRAM* has started, **slinit-inetd** closes its own copy of the
connection, as classic **inetd** does after fork: the peer sees end of
file as soon as *PROGRAM* closes its standard descriptors, even if it
keeps running. A handler still counts against **\--max-concurrent** and
**\--max-per-source** until it exits.

It is not normally invoked by hand. Setting **socket-accept** = *yes* in
a service description makes **slinit** prepend it to the service's
command — see **slinit-service**(5).

Without **socket-accept**, **slinit** hands a service its **listener**
and the service accepts for itself. That is inetd's `wait` mode, it is
what **socket-listen** has always done, and it remains the default.

## WHY THIS IS A SEPARATE PROCESS

The accept loop and the per-connection processes deliberately do not
live inside **slinit**. launchd does not put them inside launchd either:
its equivalent loop is a helper, **launchproxy**(8), handed the listener
and run as an ordinary job.

The reason carries more weight here than on Darwin, because **slinit**
may be PID 1. A per-connection lifecycle inside PID 1 would put a
process birth and death on every inbound connection into the same code
that supervises the system, and when PID 1 dies the kernel panics. Here
the fork storm belongs to a supervised service: if this helper dies,
**slinit** restarts it like anything else, and PID 1 is never in the
path.

## OPTIONS

**\--max-concurrent** *N*
:   Maximum number of connection handlers running at once; further
    connections wait for a slot. Default 64.

    **launchproxy**(8) has no such limit, but classic **inetd** does,
    for a reason worth keeping: an unbounded fork per inbound
    connection is a denial of service that costs the whole machine, not
    just the service. Raise it for a genuinely concurrent workload;
    there is no way to disable it. **socket-max-connections** in
    **slinit-service**(5) sets it for a service.

**\--max-per-source** *N*
:   Maximum number of connections from one remote IP address being
    handled, or waiting for a slot, at once. A connection past it is
    closed as soon as it is accepted. Default 0, meaning no limit, as
    **xinetd**'s *per_source* defaults to unlimited.

    The default is deliberately not restrictive, as neither is
    systemd's *MaxConnectionsPerSource*, but it means one host can
    occupy every **\--max-concurrent** slot with idle connections and
    lock every other client out. Set it, below **\--max-concurrent**,
    on every network-facing listener, in particular one reachable from
    untrusted hosts. Clients
    without an IP address, such as those of a **unix:** listener, are
    not counted. **socket-max-connections-per-source** in
    **slinit-service**(5) sets it for a service.

**\--per-source-ipv6-prefix** *LENGTH* (since 4.24.0)
:   With **\--max-per-source**, count all IPv6 clients whose addresses
    begin with the same *LENGTH* bits as one source. A host or a
    subscriber is usually given a whole */64*, or more, and can connect
    from as many of its addresses as it likes, so a limit counted per
    address does not hold it back; *64* counts such a network as one.
    It also counts together all the hosts of one local */64*. IPv4
    clients, those of an IPv6 listener included, are still counted per
    address, and link-local ones are grouped per interface. *LENGTH*
    is from 1 to 128; the default, *128*, counts each address on its
    own, as systemd's *MaxConnectionsPerSource* does. There is no
    service setting for it: give it on a **command** that runs
    **slinit-inetd** itself, with **socket-listen** and without
    **socket-accept**.

**\--fds** *stdio*|*listen-fds* (since 4.18.0)
:   Where each instance of *PROGRAM* gets its connection. *stdio*, the
    default, is described above. *listen-fds* passes it as file
    descriptor 3 with **LISTEN_FDS**=1, **LISTEN_PID** the instance's
    PID and **LISTEN_FDNAMES** the name of the listener it came from
    (the helper's own **LISTEN_FDNAMES** entry for that listener, or
    *connection*), which is how systemd passes an **Accept=yes**
    instance its connection; the instance's standard input, output and
    error are then the helper's own, the service's, so nothing is
    written to the connection but by *PROGRAM*. systemd puts the
    connection on the standard streams instead, and passes no
    **LISTEN_FDS**, when one of them is **socket**: that is *stdio*.
    To set **LISTEN_PID**
    the instance first runs the helper again (*/proc/self/exe*, or,
    without */proc*, the helper's own path as found at start), which
    sets it to its own PID and execs *PROGRAM*, keeping that PID.
    **socket-accept-fds** in **slinit-service**(5) sets it for a
    service.

**\--rlimit**=*RESOURCE*:*SOFT*:*HARD* (since 4.21.0)
:   A resource limit, in **setrlimit**(2)'s numbers, for each instance
    of *PROGRAM* and not for **slinit-inetd**, which as a Go program
    cannot start under a small **RLIMIT_AS**. Repeatable. The instance
    then runs the helper again as with *listen-fds* above, which sets the
    limits and execs *PROGRAM*; what goes wrong there is written to the
    helper's own standard error, not to the connection. A hard limit the
    helper may not raise is lowered to the nearest allowed, with a
    warning at start. slinit passes **rlimit-as**, **rlimit-data**,
    **rlimit-nproc** and **rlimit-stack** this way.

**\--quiet**
:   Do not log accepted connections. By default each one is logged with
    its peer and local address, as **launchproxy**(8) does.

**\--version** (since 3.7.0)
:   Print the version and exit. Recognised only as the sole argument.

## ENVIRONMENT

**LISTEN_FDS**
:   Number of inherited listening sockets, starting at file descriptor
    3. Required; the helper exits non-zero without it.

**LISTEN_PID**
:   When set, it must equal this process's PID. The variable survives an
    **exec** into a process that was never given the descriptors, so
    without the check a shell or wrapper between **slinit** and here
    would make the helper treat whatever file descriptor 3 happens to be
    as a listener.

None of **LISTEN_FDS**, **LISTEN_PID** or **LISTEN_FDNAMES** is passed
on to *PROGRAM*: it gets a connected socket on its standard input,
output and error, not the listeners they describe. With **\--fds**
*listen-fds* they are set anew, for the connection on file
descriptor 3.

*PROGRAM* is told about its connection in these variables, as systemd
tells an **Accept=yes** instance (since 4.21.0). The helper's own
variables of these names are not passed on, so a service that sets one
itself does not override the connection's, where under systemd the
unit's **Environment=** would.

**REMOTE_ADDR**
:   The address of the remote peer. For a TCP connection its IP address:
    an IPv4 client of an IPv6 listener is written as IPv4, and a
    link-local address has its interface, *fe80::1%eth0*. For a Unix
    socket, the absolute path the peer bound its end to, or *@* and its
    name in the abstract namespace; not set when the peer bound none,
    as most do not, or a relative path.

    **A Unix peer chooses that name itself**, so it identifies nobody:
    use the socket's permissions, or **SO_PEERCRED**. It may hold any
    character. Control characters, quotes, backslashes and bytes
    outside ASCII are written as C escapes (*\\n*, *\\"*, *\\377*), so
    the value is one line, but it can hold spaces and shell
    metacharacters: quote it.

**REMOTE_PORT**
:   The port of the remote peer, decimal. Not set for a Unix socket.

**SO_COOKIE**
:   The kernel's cookie for the connection, decimal (**SO_COOKIE** in
    **socket**(7)): what **ss -e** shows as *sk:*, there in hexadecimal.
    Not set where the kernel has none.

## EXIT STATUS

Non-zero on a configuration or setup error: no **LISTEN_FDS**, a
**LISTEN_PID** belonging to someone else, or an inherited descriptor
that is not a listening stream socket. A datagram socket has no accept
call and is reported as such.

A transient **accept** failure does not end the run: the listener is
still good, and exiting over one refused connection would take the
service down with it.

## NOTES

Each instance's standard input, output and error are all the same
connected socket, so a program that writes diagnostics to standard
error writes them **to the client**. That is inetd behaviour and
long-standing practice for this class of server, but it is worth
knowing before pointing **socket-accept** at something chatty.

A **udp:** listener cannot be used. There is nothing to accept on a
datagram socket; the service should read the socket it is passed
directly.

## SEE ALSO

**slinit**(8), **slinit-service**(5), **slinit-runner**(8),
**slinitctl**(8)

## AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
