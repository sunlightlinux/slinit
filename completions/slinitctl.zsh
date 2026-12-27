#compdef slinitctl
# Zsh completion for slinitctl
# Place in a directory in your $fpath, or source directly.

_slinitctl_services() {
    local -a services
    local sock_args=()
    local i
    for ((i=2; i < CURRENT; i++)); do
        case "${words[i]}" in
            --system|-s) sock_args+=(--system) ;;
            --user|-u)   sock_args+=(--user) ;;
            --socket-path|-p)
                if [ $((i+1)) -lt $CURRENT ]; then
                    sock_args+=(--socket-path "${words[$((i+1))]}")
                fi
                ;;
        esac
    done
    services=( ${(f)"$(slinitctl ${sock_args[@]} list 2>/dev/null | sed 's/^\[.*\] //' | sed 's/ (.*//')"} )
    # compadd, not _describe: a name is not a name:description spec.
    _wanted services expl service compadd -a services
}

_slinitctl() {
    local -a commands global_opts shutdown_types dep_types signals

    commands=(
        'action:Run a custom extra-command action'
        'activate-profile:Switch the active profile (- clears the filter)'
        'active-profile:Print the active profile'
        'add-dep:Add runtime dependency'
        'analyze:Boot analysis, as systemd-analyze\: times, the chain a service waited on, a DOT graph or an SVG plot'
        'attach:Attach to service virtual terminal'
        'boot-time:Show boot timing analysis'
        'cat:Show the services files\: description, overrides, drop-ins, and what a systemd unit reads as'
        'catlog:Show buffered service output'
        'check:check'
        'clean:Remove a stopped services directories and fd store (KIND\: runtime, state, cache, logs, configuration, fdstore, all; default runtime,cache,fdstore)'
        'completion:Output shell completion script (bash|zsh|fish)'
        'condreload:condreload'
        'condrestart:condrestart'
        'cont:cont'
        'continue:Continue (SIGCONT) a paused service'
        'daemon-reload:daemon-reload'
        'dependents:List services that depend on a service'
        'disable:Disable service (remove waits-for from boot + stop); -o disable only removes the link'
        'edit:Edit its description (or, with --overlay, an /etc/slinit.conf.d overlay) in $VISUAL/$EDITOR; installed and reloaded only if it parses'
        'enable:Enable service (add waits-for to boot + start); -o enable only makes the link'
        'force-reload:force-reload'
        'freeze:Freeze the services cgroup (cgroup v2 cgroup.freeze)'
        'getallenv:List all runtime environment variables'
        'getallenv-global:List all global environment variables'
        'graph:Export dependency graph in DOT format (Graphviz)'
        'halt:Shortcut for "shutdown <that kind>", taking the same time argument and flags'
        'help:This list, or COMMANDs options (as COMMAND --help)'
        'hibernate:hibernate'
        'hybrid-sleep:hybrid-sleep'
        'import-environment:Copy variables (names or globs) from this shells environment into the global one'
        'is-active:systemctls\: active/inactive/failed/..., exit 0 if one is active, else 3'
        'is-enabled:Exit 0 if enabled to start at boot, 1 otherwise'
        'is-failed:Exit 0 if failed, 1 otherwise'
        'is-newer-than:Exit 0 if path a is newer than b (is-older-than\: older)'
        'is-older-than:is-older-than'
        'is-started:Exit 0 if started, 1 otherwise'
        'is-system-running:starting|running|degraded|stopping; exit 0 if running'
        'kexec:Shortcut for "shutdown <that kind>", taking the same time argument and flags'
        'kill:kill'
        'list:List the loaded services, or only the failed ones, those in a state or whose name matches a pattern'
        'list-actions:List available extra-command actions'
        'list-dependencies:Tree of what a service needs (--reverse\: what needs it)'
        'list-paths:The start-on-path-* watches of loaded services'
        'list-profiles:List the profiles loaded services declare'
        'list-sockets:The socket-listen listeners of loaded services'
        'list-timers:Loaded services started on a calendar, by next run'
        'list-unit-files:The service descriptions on disk and whether each is enabled'
        'list-units:list-units'
        'list5:List services (protocol v5, detailed)'
        'load-mech:Query loader mechanism info'
        'log-level:Print or set the daemons log level (debug, info, notice, warn, error)'
        'ls:ls'
        'mask:Refuse every start of a service until unmasked (no daemon needed, but for --now, which also stops it)'
        'once:Start service but dont restart on exit'
        'pause:Pause (SIGSTOP) a running service'
        'platform:Detect and display virtualization/container platform'
        'poweroff:Shortcut for "shutdown <that kind>", taking the same time argument and flags'
        'preset:Enable or disable services as systemds preset files say, from the next boot on (no daemon needed)'
        'preset-all:The same for every systemd unit there is'
        'query-load-mech:query-load-mech'
        'query-name:Query the canonical name of a service handle'
        'reboot:Shortcut for "shutdown <that kind>", taking the same time argument and flags'
        'release:Remove active mark (stop if unrequired)'
        'reload:Re-read the description from disk; the process is not told (systemctls reload is reload-signal, or reload-or-restart)'
        'reload-all:Reload every loaded service from disk (asks a busy one, as in a transition, again for up to a second)'
        'reload-or-restart:Reload if it has a reload, else restart (start if stopped)'
        'reload-or-try-restart:reload-or-try-restart'
        'reload-signal:Send services configured reload-signal to its process'
        'reset-env:Clear all runtime setenv mutations on <svc>'
        'reset-failed:Clear the start-failed mark (all loaded services with --all or no service)'
        'restart:Restart services (stop + start)'
        'revert:Remove the overlay edit --overlay made, and reload'
        'rm-dep:Remove runtime dependency'
        'run:Start CMD as a transient one-shot service (systemd-run)'
        'rusage:Resource usage\: slinits own, all reaped children, or one running services main process'
        'service-dirs:List configured service directories'
        'set-environment:Set global environment (unset-environment K...)'
        'set-property:Change a running services resource limits now (MemoryMax=1G, ...)'
        'setenv:Set environment variable for service'
        'setenv-global:Set global environment variable'
        'show:Dump every configured field as Key=Value (scripting), and systemds ActiveState, SubState, Result, ...'
        'show-environment:show-environment'
        'shutdown:Shutdown\: type=halt|poweroff|reboot|kexec|softreboot time=+N (min)|HH\:MM, or now to kill services instead of waiting out their stop-timeouts'
        'signal:Send signal to service process (-l to list)'
        'soft-reboot:soft-reboot'
        'softreboot:Shortcut for "shutdown <that kind>", taking the same time argument and flags'
        'start:Start services (marks active)'
        'start-all:Start every service not already STARTED (skips transitional, manual=yes, refuse-manual-start, stop-pinned)'
        'status:Show detailed service status; with none, the systems overview'
        'status5:Show service status (protocol v5, detailed)'
        'stop:Stop services'
        'suspend:Put the system to sleep (STATE\: mem, freeze, standby, disk, hybrid; default mem)'
        'switch-root:From an initramfs, hand PID 1 to the real root'
        'switch_root:switch_root'
        'thaw:Thaw a frozen service'
        'trigger:Trigger a triggered service'
        'try-reload-or-restart:The same, only if started (alias\: force-reload)'
        'try-restart:Restart only if started (alias\: condrestart)'
        'unload:Unload a stopped service from memory'
        'unmask:Remove a mask'
        'unpin:Remove start/stop pins from a service'
        'unset-environment:unset-environment'
        'unsetenv:Remove environment variable'
        'unsetenv-global:Remove global environment variable'
        'untrigger:Reset trigger state'
        'wait-bus-name:Wait until a D-Bus name has an owner (needs no daemon)'
        'wake:Start without marking active'
        'whoami:The service each process belongs to (default\: slinitctls own)'
    )

    global_opts=(
        '(-p --socket-path)'{-p,--socket-path}'[Control socket path]:path:_files'
        '(-s --system)'{-s,--system}'[Connect to system service manager]'
        '(-u --user)'{-u,--user}'[Connect to user service manager]'
        '(--no-wait --no-block)'{--no-wait,--no-block}'[Do not wait for command completion]'
        '(-w --wait)'{-w,--wait}'[Fail after SEC seconds if the daemon does not reply (0 = no cap)]:sec: '
        '--pin[Pin service in started/stopped state (start/stop)]'
        '(-f --force)'{-f,--force}'[Force stop even with dependents (stop/restart)]'
        '--ignore-unstarted[Exit 0 if service already stopped (stop/restart)]'
        '(-o --offline)'{-o,--offline}'[Offline mode (enable/disable without daemon)]'
        '(-d --services-dir)'{-d,--services-dir}'[Service directory (offline mode)]:dir:_directories'
        '--from[Source service for enable/disable]:service:_slinitctl_services'
        '--use-passed-cfd[Use fd from SLINIT_CS_FD env var]'
        '--dinit-compat[disable over the dinit protocol (for a dinit daemon)]'
        '(-q --quiet)'{-q,--quiet}'[Suppress informational output]'
        '(-h --help)'{-h,--help}'[Show this help (COMMAND --help for a command)]'
        '--version[Show version]'
    )

    shutdown_types=(
        'halt:Halt the system'
        'poweroff:Power off the system'
        'reboot:Reboot the system'
        'kexec:Kexec into new kernel'
        'softreboot:Soft reboot (userspace only)'
    )

    dep_types=(
        'regular:Hard dependency'
        'waits-for:Soft dependency'
        'wants:Started beside, not waited for'
        'milestone:Milestone dependency'
        'soft:Soft dependency'
        'before:Ordering (before)'
        'after:Ordering (after)'
    )

    signals=(
        'SIGHUP' 'SIGINT' 'SIGQUIT' 'SIGKILL' 'SIGUSR1' 'SIGUSR2'
        'SIGTERM' 'SIGCONT' 'SIGSTOP' 'SIGTSTP'
        'HUP' 'INT' 'QUIT' 'KILL' 'USR1' 'USR2' 'TERM' 'CONT' 'STOP' 'TSTP'
    )

    _arguments -C \
        $global_opts \
        '1:command:->command' \
        '*::arg:->args'

    case $state in
        command)
            _describe 'command' commands
            ;;
        args)
            if [[ $PREFIX == -* ]]; then
                local -a opts
                case ${words[1]} in
                analyze) opts=('--iterations:calendar\: show the next N elapses (default 1)' '--base-time:calendar\: count from TIME, not from now' '--json:security, restart-delays\: print JSON\: pretty, short or off' '-j:security, restart-delays\: --json=pretty on a terminal, short otherwise' '--threshold:security\: fail when an exposure is above N tenths (0-100)') ;;
                catlog) opts=('--clear:Empty the buffer after showing it') ;;
                clean) opts=('--what:What to remove (runtime, state, cache, logs, configuration, fdstore, all)') ;;
                condrestart) opts=('-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)' '--no-wait:Do not wait for the outcome' '--pin:Pin the service in the state reached' '-f:Stop even when other services depend on it' '--force:Stop even when other services depend on it') ;;
                disable) opts=('--now:Also start the service (disable\: stop it) if it is not already') ;;
                edit) opts=('--overlay:Edit an /etc/slinit.conf.d overlay' '--drop-in:Edit an /etc/slinit.conf.d overlay' '--full:Edit the description itself (the default)') ;;
                enable) opts=('--now:Also start the service (disable\: stop it) if it is not already') ;;
                halt) opts=('-c:Cancel a scheduled shutdown' '--cancel:Cancel a scheduled shutdown' '--status:Show the pending shutdown' '--fast:No teardown at all\: sync and the syscall' '--superfast:The syscall alone, no sync (unwritten data is lost)' '-i:Ask for the host name first' '--interactive:Ask for the host name first' '-k:Only send the wall message; schedule nothing' '--warn:Only send the wall message; schedule nothing' '-m:The wall message' '--message:The wall message' '--firmware-setup:Reboot into the firmwares setup' '--boot-loader-menu=:Show the boot loader menu for SEC seconds' '--boot-loader-entry=:Boot entry NAME next (help lists them)' '--reboot-argument=:Pass ARG to the reboot syscall') ;;
                is-active) opts=('-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)') ;;
                is-enabled) opts=('-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)') ;;
                is-failed) opts=('-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)') ;;
                is-started) opts=('-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)') ;;
                is-system-running) opts=('--wait:Wait until the system is up or failed' '-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)') ;;
                kexec) opts=('-c:Cancel a scheduled shutdown' '--cancel:Cancel a scheduled shutdown' '--status:Show the pending shutdown' '--fast:No teardown at all\: sync and the syscall' '--superfast:The syscall alone, no sync (unwritten data is lost)' '-i:Ask for the host name first' '--interactive:Ask for the host name first' '-k:Only send the wall message; schedule nothing' '--warn:Only send the wall message; schedule nothing' '-m:The wall message' '--message:The wall message' '--firmware-setup:Reboot into the firmwares setup' '--boot-loader-menu=:Show the boot loader menu for SEC seconds' '--boot-loader-entry=:Boot entry NAME next (help lists them)' '--reboot-argument=:Pass ARG to the reboot syscall') ;;
                list) opts=('--failed:Only the services that failed' '--tree:As a tree\: below each service, the ones it depends on' '-t:service lists every one, any other unit type none' '--type:service lists every one, any other unit type none' '--state:Only services in one of these states (as shows ActiveState, SubState, LoadState)' '--json:Print JSON\: pretty, short or off' '-j:--json=pretty on a terminal, short otherwise') ;;
                list-dependencies) opts=('-r:What needs the service, not what it needs' '--reverse:What needs the service, not what it needs' '--depth:Stop N levels down (0\: no limit)' '--level:Stop N levels down (0\: no limit)') ;;
                list-unit-files) opts=('-t:service lists every one, any other unit type none' '--type:service lists every one, any other unit type none' '--state:Only the files in one of these states (enabled, disabled, masked, bad)' '--no-legend:Leave out the header and the count' '--legend:Print the header and the count (yes, the default) or not') ;;
                ls) opts=('--failed:Only the services that failed' '--tree:As a tree\: below each service, the ones it depends on' '-t:service lists every one, any other unit type none' '--type:service lists every one, any other unit type none' '--state:Only services in one of these states (as shows ActiveState, SubState, LoadState)' '--json:Print JSON\: pretty, short or off' '-j:--json=pretty on a terminal, short otherwise') ;;
                mask) opts=('--now:Also stop the service') ;;
                poweroff) opts=('-c:Cancel a scheduled shutdown' '--cancel:Cancel a scheduled shutdown' '--status:Show the pending shutdown' '--fast:No teardown at all\: sync and the syscall' '--superfast:The syscall alone, no sync (unwritten data is lost)' '-i:Ask for the host name first' '--interactive:Ask for the host name first' '-k:Only send the wall message; schedule nothing' '--warn:Only send the wall message; schedule nothing' '-m:The wall message' '--message:The wall message' '--firmware-setup:Reboot into the firmwares setup' '--boot-loader-menu=:Show the boot loader menu for SEC seconds' '--boot-loader-entry=:Boot entry NAME next (help lists them)' '--reboot-argument=:Pass ARG to the reboot syscall') ;;
                preset) opts=('--preset-mode:Only enable (enable-only), only disable (disable-only), or both (full, the default)') ;;
                preset-all) opts=('--preset-mode:Only enable (enable-only), only disable (disable-only), or both (full, the default)') ;;
                reboot) opts=('-c:Cancel a scheduled shutdown' '--cancel:Cancel a scheduled shutdown' '--status:Show the pending shutdown' '--fast:No teardown at all\: sync and the syscall' '--superfast:The syscall alone, no sync (unwritten data is lost)' '-i:Ask for the host name first' '--interactive:Ask for the host name first' '-k:Only send the wall message; schedule nothing' '--warn:Only send the wall message; schedule nothing' '-m:The wall message' '--message:The wall message' '--firmware-setup:Reboot into the firmwares setup' '--boot-loader-menu=:Show the boot loader menu for SEC seconds' '--boot-loader-entry=:Boot entry NAME next (help lists them)' '--reboot-argument=:Pass ARG to the reboot syscall') ;;
                release) opts=('--no-wait:Do not wait for the outcome' '--pin:Pin the service in the state reached' '-f:Stop even when other services depend on it' '--force:Stop even when other services depend on it' '--ignore-unstarted:Exit 0 when the service is already stopped' '-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)') ;;
                reload-or-restart) opts=('-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)' '--no-wait:Do not wait for the outcome' '--pin:Pin the service in the state reached' '-f:Stop even when other services depend on it' '--force:Stop even when other services depend on it') ;;
                reset-failed) opts=('--all:Every loaded service') ;;
                restart) opts=('--no-wait:Do not wait for the outcome' '--pin:Pin the service in the state reached' '-f:Stop even when other services depend on it' '--force:Stop even when other services depend on it' '--ignore-unstarted:Exit 0 when the service is already stopped' '-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)') ;;
                run) opts=('-u:The transient services name' '--unit:The transient services name' '--description:Its description' '--type:process (the default) or scripted' '--service-type:systemd-runs\: simple and exec are process, oneshot is scripted' '-r:Keep it started after its command has ended (a scripted one always is)' '--remain-after-exit:Keep it started after its command has ended (a scripted one always is)' '--wait:Wait until it has started (scripted\: finished); not systemd-runs wait for the end' '-G:Wait until it stops, then unload it; systemd-runs only unloads, without waiting' '--collect:Wait until it stops, then unload it; systemd-runs only unloads, without waiting' '-q:Print nothing but errors' '--quiet:Print nothing but errors' '--slice:Run it in this cgroup slice' '--nice:Its nice value' '-E:Set an environment variable (repeatable); KEY alone\: the callers value' '--setenv:Set an environment variable (repeatable); KEY alone\: the callers value' '--run-as:Run as this user' '--uid:systemd-runs spelling of --run-as' '--gid:Run with this group' '--working-directory:Run in DIR' '-d:Run in the current directory' '--same-dir:Run in the current directory' '--on-active:Start it after DURATION' '--on-calendar:Start it at the times SPEC names' '--on-boot:Start it DURATION after the boot' '--on-startup:The same\: slinit starts with the boot' '--on-unit-active:Start it again DURATION after each start' '--on-unit-inactive:Start it again DURATION after each end' '--on-clock-change:Start it when the clock is set' '--on-timezone-change:Start it when the time zone changes' '--timer-property:A [Timer] setting, RandomizedDelaySec=1min (repeatable)' '--path-property:A [Path] setting, PathChanged=/etc/foo (repeatable)' '-p:Any service setting (repeatable)' '--property:Any service setting (repeatable)') ;;
                set-property) opts=('--runtime:Accepted for systemctl; every change is until the next restart') ;;
                show) opts=('-p:Only these keys' '--property:Only these keys' '-P:Only the value of this key' '--value:Only the values, without Key=' '-l:Add every configured field, as show prints them' '--long:Add every configured field, as show prints them' '--full:Add every configured field, as show prints them') ;;
                shutdown) opts=('-c:Cancel a scheduled shutdown' '--cancel:Cancel a scheduled shutdown' '--status:Show the pending shutdown' '--fast:No teardown at all\: sync and the syscall' '--superfast:The syscall alone, no sync (unwritten data is lost)' '-i:Ask for the host name first' '--interactive:Ask for the host name first' '-k:Only send the wall message; schedule nothing' '--warn:Only send the wall message; schedule nothing' '-m:The wall message' '--message:The wall message' '--firmware-setup:Reboot into the firmwares setup' '--boot-loader-menu=:Show the boot loader menu for SEC seconds' '--boot-loader-entry=:Boot entry NAME next (help lists them)' '--reboot-argument=:Pass ARG to the reboot syscall') ;;
                signal) opts=('-l:List the signal names' '--list:List the signal names' '--kill-whom=:main\: the main process alone; all\: its process group (the default)' '--kill-who=:main\: the main process alone; all\: its process group (the default)') ;;
                soft-reboot) opts=('-c:Cancel a scheduled shutdown' '--cancel:Cancel a scheduled shutdown' '--status:Show the pending shutdown' '--fast:No teardown at all\: sync and the syscall' '--superfast:The syscall alone, no sync (unwritten data is lost)' '-i:Ask for the host name first' '--interactive:Ask for the host name first' '-k:Only send the wall message; schedule nothing' '--warn:Only send the wall message; schedule nothing' '-m:The wall message' '--message:The wall message' '--firmware-setup:Reboot into the firmwares setup' '--boot-loader-menu=:Show the boot loader menu for SEC seconds' '--boot-loader-entry=:Boot entry NAME next (help lists them)' '--reboot-argument=:Pass ARG to the reboot syscall') ;;
                softreboot) opts=('-c:Cancel a scheduled shutdown' '--cancel:Cancel a scheduled shutdown' '--status:Show the pending shutdown' '--fast:No teardown at all\: sync and the syscall' '--superfast:The syscall alone, no sync (unwritten data is lost)' '-i:Ask for the host name first' '--interactive:Ask for the host name first' '-k:Only send the wall message; schedule nothing' '--warn:Only send the wall message; schedule nothing' '-m:The wall message' '--message:The wall message' '--firmware-setup:Reboot into the firmwares setup' '--boot-loader-menu=:Show the boot loader menu for SEC seconds' '--boot-loader-entry=:Boot entry NAME next (help lists them)' '--reboot-argument=:Pass ARG to the reboot syscall') ;;
                start) opts=('--no-wait:Do not wait for the outcome' '--pin:Pin the service in the state reached' '-f:Stop even when other services depend on it' '--force:Stop even when other services depend on it' '--ignore-unstarted:Exit 0 when the service is already stopped' '-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)') ;;
                status) opts=('-l:Add every configured field, as show prints them' '--long:Add every configured field, as show prints them' '--full:Add every configured field, as show prints them' '--json:Print JSON\: pretty, short or off' '-j:--json=pretty on a terminal, short otherwise' '-n:Show the last N log lines (default 10, 0 for none)' '--lines:Show the last N log lines (default 10, 0 for none)') ;;
                status5) opts=('-l:Add every configured field, as show prints them' '--long:Add every configured field, as show prints them' '--full:Add every configured field, as show prints them') ;;
                stop) opts=('--no-wait:Do not wait for the outcome' '--pin:Pin the service in the state reached' '-f:Stop even when other services depend on it' '--force:Stop even when other services depend on it' '--ignore-unstarted:Exit 0 when the service is already stopped' '-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)') ;;
                suspend) opts=('-i:Sleep even when a program inhibits it' '--ignore-inhibitors:Sleep even when a program inhibits it' '--no-coordination:Ask PID 1 directly, not slinit-logind' '--using=:Run PROGRAM instead of the kernel write (repeatable)') ;;
                try-reload-or-restart) opts=('-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)' '--no-wait:Do not wait for the outcome' '--pin:Pin the service in the state reached' '-f:Stop even when other services depend on it' '--force:Stop even when other services depend on it') ;;
                try-restart) opts=('-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)' '--no-wait:Do not wait for the outcome' '--pin:Pin the service in the state reached' '-f:Stop even when other services depend on it' '--force:Stop even when other services depend on it') ;;
                unmask) opts=('--now:Not supported\: start the service with slinitctl start') ;;
                wake) opts=('--no-wait:Do not wait for the outcome' '--pin:Pin the service in the state reached' '-f:Stop even when other services depend on it' '--force:Stop even when other services depend on it' '--ignore-unstarted:Exit 0 when the service is already stopped' '-q:Print nothing; the exit status answers' '--quiet:Print nothing; the exit status answers' '--no-block:Do not wait for the outcome (systemctls --no-wait)') ;;
                esac
                opts+=('--help:Show the command help')
                _describe 'option' opts
                return
            fi
            case ${words[1]} in
                attach|cat|catlog|clean|condrestart|cont|continue|dependents|disable|edit|enable|force-reload|freeze|getallenv|is-active|is-enabled|is-failed|is-started|kill|list-actions|list-dependencies|mask|once|pause|preset|query-name|release|reload|reload-or-restart|reload-signal|reset-env|reset-failed|restart|revert|rusage|set-property|show|start|status|status5|stop|thaw|trigger|try-reload-or-restart|try-restart|unload|unmask|unpin|untrigger|wake)
                    _slinitctl_services
                    ;;
                shutdown)
                    _describe 'shutdown type' shutdown_types
                    ;;
                signal)
                    case $CURRENT in
                        2) _describe 'signal' signals ;;
                        3) _slinitctl_services ;;
                    esac
                    ;;
                setenv|unsetenv)
                    case $CURRENT in
                        2) _slinitctl_services ;;
                    esac
                    ;;
                add-dep|rm-dep)
                    case $CURRENT in
                        2) _slinitctl_services ;;
                        3) _describe 'dependency type' dep_types ;;
                        4) _slinitctl_services ;;
                    esac
                    ;;
            esac
            ;;
    esac
}

_slinitctl "$@"
