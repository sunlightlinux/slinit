# fish completion for slinit-supervise-daemon
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-supervise-daemon -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-supervise-daemon
    complete -c $__c -l capabilities -d 'ambient+bounding caps'
    complete -c $__c -s d -l chdir -rF -d 'chdir before exec'
    complete -c $__c -s r -l chroot -rF -d 'chroot before exec'
    complete -c $__c -s e -l env -d 'KEY=VAL append env var (repeatable)'
    complete -c $__c -s x -l exec -rF -d 'binary to run under supervision'
    complete -c $__c -s g -l group -d 'daemon primary group'
    complete -c $__c -s A -l healthcheck-delay -d 'same'
    complete -c $__c -s a -l healthcheck-timer -d 'runs no healthcheck (init.d hook not owned by us)'
    complete -c $__c -s h -l help -d 'this help'
    complete -c $__c -s I -l ionice -d 'CLASS[:LEVEL] ioprio_set (rt|be|idle)'
    complete -c $__c -s N -l nicelevel -d 'setpriority(2)'
    complete -c $__c -l no-new-privs
    complete -c $__c -l notify -d 'readiness protocol — supervise-daemon is the'
    complete -c $__c -l oom-score-adj -d '/proc/PID/oom_score_adj'
    complete -c $__c -s p -l pidfile -rF -d 'supervisor pidfile (daemon pid at PATH.daemon)'
    complete -c $__c -s D -l respawn-delay -d 'fixed delay before restart (default 0)'
    complete -c $__c -l respawn-delay-cap -d 'ceiling for stepped delay (default 30sec)'
    complete -c $__c -l respawn-delay-step -d 'delay increment per restart (default 128ms)'
    complete -c $__c -s m -l respawn-max -d 'max restarts within period; 0 = unlimited (default 10)'
    complete -c $__c -s P -l respawn-period -d 'window used to count restarts (default 120sec)'
    complete -c $__c -s R -l retry -d '"N" or "TERM/30/KILL/5" (default TERM/5)'
    complete -c $__c -l secbits -d 'PR_SET_SECUREBITS'
    complete -c $__c -s s -l signal -d 'send SIG to the supervised daemon'
    complete -c $__c -s S -l start -d 'start & supervise the daemon'
    complete -c $__c -s 2 -l stderr -rF -d 'redirect daemon stderr (appended)'
    complete -c $__c -l stderr-logger -d 'pipe stderr to CMDs stdin'
    complete -c $__c -s 0 -l stdin -rF -d 'redirect daemon stdin'
    complete -c $__c -s 1 -l stdout -rF -d 'redirect daemon stdout (appended)'
    complete -c $__c -l stdout-logger -d 'pipe stdout to CMDs stdin'
    complete -c $__c -s K -l stop -d 'stop the supervisor (and its daemon)'
    complete -c $__c -s k -l umask -d 'process umask'
    complete -c $__c -s u -l user -d 'USER[:GROUP] drop credentials before exec'
    complete -c $__c -s v -l verbose -d 'extra diagnostics on stderr'
    complete -c $__c -s V -l version -d 'version string'
end
