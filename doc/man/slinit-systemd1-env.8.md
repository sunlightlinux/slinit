% SLINIT-SYSTEMD1-ENV 8 "2026-12-02" "slinit" "Sunlight Linux"

# NAME

slinit-systemd1-env - the session bus's systemd1 environment methods for a slinit user instance

# SYNOPSIS

**slinit-systemd1-env** [**-p** *socket*]

# DESCRIPTION

A desktop session hands its variables (*DISPLAY*, *WAYLAND_DISPLAY*,
*XDG_CURRENT_DESKTOP* ...) to the services of the user's manager by
calling *org.freedesktop.systemd1.Manager* on the session bus:
**dbus-update-activation-environment --systemd**, gnome-session and
plasma do. A slinit user instance (**slinit --user**) does not serve
that interface, so those calls reach nothing and the session must run
**slinitctl --user import-environment** itself.

**slinit-systemd1-env** (since 4.14.0) owns *org.freedesktop.systemd1*
on the session bus and answers the environment methods of
*org.freedesktop.systemd1.Manager* at */org/freedesktop/systemd1*:

**SetEnvironment**(*as* assignments)
:   Each *NAME*=*VALUE* becomes **slinitctl --user setenv-global**.

**UnsetEnvironment**(*as* names)
:   Each *NAME* (or *NAME*=*VALUE*, as systemd takes it) becomes
    **slinitctl --user unsetenv-global** *NAME*.

**UnsetAndSetEnvironment**(*as* names, *as* assignments)
:   Both, unsets first.

Every name and assignment is checked before anything changes, as
systemd does; an invalid one fails the call with
*org.freedesktop.DBus.Error.InvalidArgs*. A caller whose uid (as the bus
reports it) is not the user's is refused with *AccessDenied*.

It is not systemd. Every other method of the interface is unknown, as
if nobody owned the name. Because owning the name tells a program that
looks for it that a manager answers there, the service is opt-in: it is
never started by D-Bus activation, and it refuses to start when the
name is already owned (a **systemd --user**). It creates
*$XDG_RUNTIME_DIR/systemd* (empty), which
**dbus-update-activation-environment --systemd** takes as the sign that a
user manager runs; without it that program ignores **--systemd**.

To use it, give the user instance a service for it, for instance in
*~/.config/slinit.d/systemd1-env* (or */etc/slinit.d/user/* for every
user), and make **boot** wait for it:

    type = process
    command = /usr/bin/slinit-systemd1-env
    restart = yes

The session bus must be up when it starts: with the session bus started
by the user instance (dbus-broker or dbus-daemon from *dbus.socket*),
add **depends-on: dbus**.

# OPTIONS

**-p** *socket*
:   The user instance's control socket. Default: *$SLINIT_SOCKET_PATH*,
    else *$XDG_RUNTIME_DIR/slinitctl*, else *~/.slinitctl*, as
    **slinitctl --user** finds it.

**\--version**
:   Print the version and exit.

# SEE ALSO

**slinit**(8), **slinitctl**(8), **dbus-update-activation-environment**(1)
