% SLINIT-AC-POWER 1 "2026-11-30" "slinit" "Sunlight Linux"

# NAME

slinit-ac-power - report whether the machine runs on external power
(systemd-ac-power compatible)

# SYNOPSIS

**slinit-ac-power** [*OPTIONS*]

# DESCRIPTION

**slinit-ac-power** exits 0 when the machine runs on external power and
1 when it runs on battery (since 4.10.0): systemd's **systemd-ac-power**(1),
for scripts that should wait for the charger, such as a backup or a cron
job.

```
slinit-ac-power || exit 0      # skip on battery
```

The answer is the one **condition-ac-power** gives a service
(**slinit-service**(5)) and slinit-logind reports as *OnExternalPower*,
decided as systemd decides it from */sys/class/power_supply*: on AC when
a supply that is not a battery is online (a USB one only while it draws
power, as its type-C port's power role says), on battery when none is
and a battery of the machine is discharging, and on AC when neither (no
supply at all, a charged battery). A device's battery, a wireless
mouse's, does not count.

# OPTIONS

**-v**, **\--verbose**
:   Also print *yes* or *no*.

**\--low**
:   Exit 0 instead when the machine is off external power and its
    battery is at or below 5% (none above it, and every one readable),
    as systemd's suspend-then-hibernate checks.

**-h**, **\--help**, **\--version**
:   Print the usage or the version.

# EXIT STATUS

0 when the answer is yes (on AC; with **\--low**, low on battery), 1
otherwise or for a bad option.

# SEE ALSO

**systemd-ac-power**(1), **slinit-service**(5), **slinit-logind**(8)

# AUTHORS

Ionut Nechita and contributors. slinit is licensed under Apache 2.0.
