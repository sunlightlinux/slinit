# Fish completion for slinitctl
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

# Helper: list services from running daemon
function __slinitctl_services
    slinitctl --system list 2>/dev/null | string replace -r '^\[.*\] ' '' | string replace -r ' \(.*' ''
end

# Subcommands
set -l commands action activate-profile active-profile add-dep analyze attach boot-time cat catlog clean completion condrestart cont continue daemon-reload dependents disable edit enable force-reload freeze getallenv getallenv-global graph halt hibernate hybrid-sleep import-environment is-active is-enabled is-failed is-newer-than is-older-than is-started is-system-running kexec kill list list-actions list-dependencies list-paths list-profiles list-sockets list-timers list-unit-files list-units list5 load-mech log-level ls mask once pause platform poweroff query-load-mech query-name reboot release reload reload-all reload-or-restart reload-signal reset-env reset-failed restart revert rm-dep run rusage service-dirs set-environment set-property setenv setenv-global show show-environment shutdown signal soft-reboot softreboot start start-all status status5 stop suspend switch-root switch_root thaw trigger try-reload-or-restart try-restart unload unmask unpin unset-environment unsetenv unsetenv-global untrigger wake whoami

# Disable file completions by default
complete -c slinitctl -f

# Global flags
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -s p -l socket-path -rF -d 'Control socket path'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -s s -l system -d 'System service manager'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -s u -l user -d 'User service manager'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -l no-wait -d 'Do not wait for completion'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -l pin -d 'Pin service state'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -s f -l force -d 'Force stop'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -l ignore-unstarted -d 'Exit 0 if already stopped'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -s o -l offline -d 'Offline mode'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -s d -l services-dir -rF -d 'Service directory'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -l from -rfa '(__slinitctl_services)' -d 'Source service'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -l use-passed-cfd -d 'Use SLINIT_CS_FD'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -s q -l quiet -d 'Suppress output'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -s h -l help -d 'Show help'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -l version -d 'Show version'

# Subcommand completions
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a action -d 'Run a custom extra-command action'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a activate-profile -d 'Switch the active profile (- clears the filter)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a active-profile -d 'Print the active profile'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a add-dep -d 'Add runtime dependency'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a analyze -d 'analyze'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a attach -d 'Attach to service virtual terminal'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a boot-time -d 'Show boot timing analysis'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a cat -d 'Show the services files: description, overrides, drop-ins, and what a systemd unit reads as'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a catlog -d 'Show buffered service output'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a clean -d 'Remove a stopped services directories and fd store (KIND: runtime, state, cache, logs, configuration, fdstore, all; default runtime,cache,fdstore)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a completion -d 'Output shell completion script (bash|zsh|fish)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a condrestart -d 'condrestart'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a cont -d 'cont'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a continue -d 'Continue (SIGCONT) a paused service'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a daemon-reload -d 'daemon-reload'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a dependents -d 'List services that depend on a service'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a disable -d 'Disable service (remove waits-for from boot + stop)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a edit -d 'Edit its description (or, with --overlay, an /etc/slinit.conf.d overlay) in $VISUAL/$EDITOR; installed and reloaded only if it parses'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a enable -d 'Enable service (add waits-for to boot + start)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a force-reload -d 'force-reload'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a freeze -d 'Freeze the services cgroup (cgroup v2 cgroup.freeze)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a getallenv -d 'List all runtime environment variables'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a getallenv-global -d 'List all global environment variables'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a graph -d 'Export dependency graph in DOT format (Graphviz)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a halt -d 'Shortcut for "shutdown <that kind>", taking the same time argument and flags'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a hibernate -d 'hibernate'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a hybrid-sleep -d 'hybrid-sleep'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a import-environment -d 'Copy variables (names or globs) from this shells environment into the global one'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a is-active -d 'systemctls: active/inactive/failed/..., exit 0 if one is active, else 3'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a is-enabled -d 'Exit 0 if enabled to start at boot, 1 otherwise'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a is-failed -d 'Exit 0 if failed, 1 otherwise'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a is-newer-than -d 'Exit 0 if path a is newer than b (is-older-than: older)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a is-older-than -d 'is-older-than'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a is-started -d 'Exit 0 if started, 1 otherwise'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a is-system-running -d 'starting|running|degraded|stopping; exit 0 if running'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a kexec -d 'kexec'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a kill -d 'kill'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a list -d 'List all loaded services, or only the failed ones'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a list-actions -d 'List available extra-command actions'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a list-dependencies -d 'Tree of what a service needs (--reverse: what needs it)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a list-paths -d 'The start-on-path-* watches of loaded services'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a list-profiles -d 'List the profiles loaded services declare'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a list-sockets -d 'The socket-listen listeners of loaded services'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a list-timers -d 'Loaded services started on a calendar, by next run'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a list-unit-files -d 'The service descriptions on disk and whether each is enabled'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a list-units -d 'list-units'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a list5 -d 'List services (protocol v5, detailed)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a load-mech -d 'Query loader mechanism info'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a log-level -d 'Print or set the daemons log level (debug, info, notice, warn, error)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a ls -d 'ls'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a mask -d 'Refuse every start of a service until unmasked (no daemon needed)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a once -d 'Start service but dont restart on exit'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a pause -d 'Pause (SIGSTOP) a running service'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a platform -d 'Detect and display virtualization/container platform'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a poweroff -d 'poweroff'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a query-load-mech -d 'query-load-mech'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a query-name -d 'Query the canonical name of a service handle'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a reboot -d '| --reboot-argument=ARG Where the next boot goes, asked of login1 first'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a release -d 'Remove active mark (stop if unrequired)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a reload -d 'Reload service configuration from disk'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a reload-all -d 'Reload every loaded service from disk (skips transitional)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a reload-or-restart -d 'Reload if it has a reload, else restart (start if stopped)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a reload-signal -d 'Send services configured reload-signal to its process'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a reset-env -d 'Clear all runtime setenv mutations on <svc>'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a reset-failed -d 'Clear the start-failed mark (all loaded services with --all)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a restart -d 'Restart services (stop + start)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a revert -d 'Remove the overlay edit --overlay made, and reload'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a rm-dep -d 'Remove runtime dependency'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a run -d 'Start CMD as a transient one-shot service (systemd-run)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a rusage -d 'Resource usage: slinits own, all reaped children, or one running services main process'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a service-dirs -d 'List configured service directories'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a set-environment -d 'Set global environment (unset-environment K...)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a set-property -d 'Change a running services resource limits now (MemoryMax=1G, ...)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a setenv -d 'Set environment variable for service'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a setenv-global -d 'Set global environment variable'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a show -d 'Dump every configured field as Key=Value (scripting)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a show-environment -d 'show-environment'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a shutdown -d 'Shutdown: type=halt|poweroff|reboot|kexec|softreboot time=+N (min)|HH:MM, or now to kill services instead of waiting out their stop-timeouts'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a signal -d 'Send signal to service process (-l to list)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a soft-reboot -d 'soft-reboot'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a softreboot -d 'softreboot'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a start -d 'Start services (marks active)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a start-all -d 'Start every service not already STARTED (skips transitional, manual=yes, refuse-manual-start, stop-pinned)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a status -d 'Show detailed service status; with none, the systems overview'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a status5 -d 'Show service status (protocol v5, detailed)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a stop -d 'Stop services'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a suspend -d 'Put the system to sleep (STATE: mem, freeze, standby, disk, hybrid; default mem)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a switch-root -d 'From an initramfs, hand PID 1 to the real root'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a switch_root -d 'switch_root'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a thaw -d 'Thaw a frozen service'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a trigger -d 'Trigger a triggered service'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a try-reload-or-restart -d 'The same, only if started (alias: force-reload)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a try-restart -d 'Restart only if started (alias: condrestart)'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a unload -d 'Unload a stopped service from memory'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a unmask -d 'Remove a mask'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a unpin -d 'Remove start/stop pins from a service'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a unset-environment -d 'unset-environment'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a unsetenv -d 'Remove environment variable'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a unsetenv-global -d 'Remove global environment variable'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a untrigger -d 'Reset trigger state'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a wake -d 'Start without marking active'
complete -c slinitctl -n "not __fish_seen_subcommand_from $commands" -a whoami -d 'The service each process belongs to (default: slinitctls own)'

# Service name completions for commands that take a service argument
for cmd in attach cat catlog clean condrestart cont continue dependents disable edit enable force-reload freeze getallenv is-active is-enabled is-failed is-started kill list-actions list-dependencies mask once pause query-name release reload reload-or-restart reload-signal reset-env restart revert set-property show start status status5 stop thaw trigger try-reload-or-restart try-restart unload unmask unpin untrigger wake
    complete -c slinitctl -n "__fish_seen_subcommand_from $cmd" -a '(__slinitctl_services)' -d 'Service'
end

# shutdown type completions
complete -c slinitctl -n "__fish_seen_subcommand_from shutdown" -a 'halt poweroff reboot kexec softreboot' -d 'Shutdown type'

# signal completions
complete -c slinitctl -n "__fish_seen_subcommand_from signal" -a 'SIGHUP SIGINT SIGQUIT SIGKILL SIGUSR1 SIGUSR2 SIGTERM SIGCONT SIGSTOP SIGTSTP HUP INT QUIT KILL USR1 USR2 TERM CONT STOP TSTP' -d 'Signal'

# add-dep / rm-dep: dep type completions
complete -c slinitctl -n "__fish_seen_subcommand_from add-dep rm-dep" -a 'regular waits-for milestone soft before after' -d 'Dependency type'

# setenv/unsetenv: service name for first arg
for cmd in setenv unsetenv
    complete -c slinitctl -n "__fish_seen_subcommand_from $cmd" -a '(__slinitctl_services)' -d 'Service'
end
