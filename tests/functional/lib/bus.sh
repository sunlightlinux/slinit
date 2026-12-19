#!/bin/sh
# For the cases with .d/image = bus, in the guest: the system bus, polkitd
# and slinit-logind come up, and probes/login-bus drives them.

setup_bus() {
    for _u in "messagebus 81" "polkitd 102" "alice 1000" "bob 1001" "carol 1002"; do
        set -- $_u
        echo "$1:x:$2:$2:$1:/home/$1:/bin/sh" >> /etc/passwd
        echo "$1:x:$2:" >> /etc/group
        mkdir -p "/home/$1" && chown "$2:$2" "/home/$1"
    done
    # What the packages' install scripts do: the archive has only root's files.
    chown 0:81 /usr/libexec/dbus-daemon-launch-helper
    chmod 4750 /usr/libexec/dbus-daemon-launch-helper
    mkdir -p /etc/polkit-1/rules.d
    chown -R polkitd /etc/polkit-1/rules.d /usr/share/polkit-1/rules.d
    echo 0123456789abcdef0123456789abcdef > /etc/machine-id
    slinitctl --system start logind
    _n=0
    until dbus-send --system --print-reply --dest=org.freedesktop.login1 / \
        org.freedesktop.DBus.Peer.Ping >/dev/null 2>&1; do
        _n=$((_n + 1))
        if [ $_n -gt 300 ]; then
            echo "slinit-logind did not come onto the bus"
            return 1
        fi
        sleep 0.1
    done
    slinitctl --system start dbus
    slinitctl --system start polkitd
}

# run_bus_scenarios NAME...: each scenario is one check of the case, its
# own checks are in the output.
run_bus_scenarios() {
    _TESTS_RUN=$((_TESTS_RUN + 1))
    if ! setup_bus; then
        _TESTS_FAILED=$((_TESTS_FAILED + 1))
        echo "FAIL: no system bus"
        tail -20 /run/dbus.log /run/logind.log /var/log/slinit-logind.log
        return
    fi
    for _s in "$@"; do
        _TESTS_RUN=$((_TESTS_RUN + 1))
        if ! login-bus "$_s"; then
            _TESTS_FAILED=$((_TESTS_FAILED + 1))
            echo "FAIL: scenario $_s"
            echo "--- dbus"; tail -20 /run/dbus.log
            echo "--- logind"; tail -40 /var/log/slinit-logind.log
        fi
    done
}
