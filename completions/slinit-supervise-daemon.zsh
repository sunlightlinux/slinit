#compdef slinit-supervise-daemon
# zsh completion for slinit-supervise-daemon
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-supervise-daemon -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_supervise_daemon() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--capabilities:ambient+bounding caps'
        '-d:chdir before exec'
        '--chdir:chdir before exec'
        '-r:chroot before exec'
        '--chroot:chroot before exec'
        '-e:KEY=VAL append env var (repeatable)'
        '--env:KEY=VAL append env var (repeatable)'
        '-x:binary to run under supervision'
        '--exec:binary to run under supervision'
        '-g:daemon primary group'
        '--group:daemon primary group'
        '-A:same'
        '--healthcheck-delay:same'
        '-a:runs no healthcheck (init.d hook not owned by us)'
        '--healthcheck-timer:runs no healthcheck (init.d hook not owned by us)'
        '-h:this help'
        '--help:this help'
        '-I:CLASS[\:LEVEL] ioprio_set (rt|be|idle)'
        '--ionice:CLASS[\:LEVEL] ioprio_set (rt|be|idle)'
        '-N:setpriority(2)'
        '--nicelevel:setpriority(2)'
        '--no-new-privs:'
        '--notify:readiness protocol — supervise-daemon is the'
        '--oom-score-adj:/proc/PID/oom_score_adj'
        '-p:supervisor pidfile (daemon pid at PATH.daemon)'
        '--pidfile:supervisor pidfile (daemon pid at PATH.daemon)'
        '-D:fixed delay before restart (default 0)'
        '--respawn-delay:fixed delay before restart (default 0)'
        '--respawn-delay-cap:ceiling for stepped delay (default 30sec)'
        '--respawn-delay-step:delay increment per restart (default 128ms)'
        '-m:max restarts within period; 0 = unlimited (default 10)'
        '--respawn-max:max restarts within period; 0 = unlimited (default 10)'
        '-P:window used to count restarts (default 120sec)'
        '--respawn-period:window used to count restarts (default 120sec)'
        '-R:"N" or "TERM/30/KILL/5" (default TERM/5)'
        '--retry:"N" or "TERM/30/KILL/5" (default TERM/5)'
        '--secbits:PR_SET_SECUREBITS'
        '-s:send SIG to the supervised daemon'
        '--signal:send SIG to the supervised daemon'
        '-S:start & supervise the daemon'
        '--start:start & supervise the daemon'
        '-2:redirect daemon stderr (appended)'
        '--stderr:redirect daemon stderr (appended)'
        '--stderr-logger:pipe stderr to CMDs stdin'
        '-0:redirect daemon stdin'
        '--stdin:redirect daemon stdin'
        '-1:redirect daemon stdout (appended)'
        '--stdout:redirect daemon stdout (appended)'
        '--stdout-logger:pipe stdout to CMDs stdin'
        '-K:stop the supervisor (and its daemon)'
        '--stop:stop the supervisor (and its daemon)'
        '-k:process umask'
        '--umask:process umask'
        '-u:USER[\:GROUP] drop credentials before exec'
        '--user:USER[\:GROUP] drop credentials before exec'
        '-v:extra diagnostics on stderr'
        '--verbose:extra diagnostics on stderr'
        '-V:version string'
        '--version:version string'
    )
    case $words[CURRENT-1] in
        -d|--chdir) _files; return ;;
        -r|--chroot) _files; return ;;
        -x|--exec) _files; return ;;
        -p|--pidfile) _files; return ;;
        -2|--stderr) _files; return ;;
        -0|--stdin) _files; return ;;
        -1|--stdout) _files; return ;;
    esac
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_supervise_daemon "$@"
