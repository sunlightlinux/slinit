#compdef slinit-start-stop-daemon
# zsh completion for slinit-start-stop-daemon
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-start-stop-daemon -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_start_stop_daemon() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-b:fork and detach'
        '--background:fork and detach'
        '--capabilities:ambient+bounding caps (comma-separated names or numbers)'
        '-d:change to DIR before exec'
        '--chdir:change to DIR before exec'
        '-r:chroot to DIR before exec'
        '--chroot:chroot to DIR before exec'
        '-c:USER[\:GROUP] change to user (and optional group) on start'
        '--chuid:USER[\:GROUP] change to user (and optional group) on start'
        '-e:KEY=VAL append env var (repeatable)'
        '--env:KEY=VAL append env var (repeatable)'
        '-x:match/spawn this executable'
        '--exec:match/spawn this executable'
        '-g:change to this group on start'
        '--group:change to this group on start'
        '-h:show this help'
        '--help:show this help'
        '-i:name/exec match against argv[1] when exe is an interpreter'
        '--interpreted:name/exec match against argv[1] when exe is an interpreter'
        '-I:CLASS[\:LEVEL] apply ioprio_set (class rt|be|idle)'
        '--ionice:CLASS[\:LEVEL] apply ioprio_set (class rt|be|idle)'
        '-m:write --pidfile after fork'
        '--make-pidfile:write --pidfile after fork'
        '-n:match /proc/PID/comm'
        '--name:match /proc/PID/comm'
        '-N:apply nice(2) level'
        '--nicelevel:apply nice(2) level'
        '--no-new-privs:set PR_SET_NO_NEW_PRIVS before exec'
        '--notify:readiness=MODE none | manual | pidfile | fd\:N | stderr | signal[\:SIG]'
        '-o:return 0 when already-running / not-running'
        '--oknodo:return 0 when already-running / not-running'
        '--oom-score-adj:set /proc/PID/oom_score_adj'
        '-p:read/write PID from/to this file'
        '--pidfile:read/write PID from/to this file'
        '-P:print dots each second during wait loops'
        '--progress:print dots each second during wait loops'
        '-q:silence non-error output'
        '--quiet:silence non-error output'
        '-R:escalation\: "N" or "TERM/30/KILL/5"'
        '--retry:escalation\: "N" or "TERM/30/KILL/5"'
        '--scheduler:other|fifo|rr|batch|idle (sched_setattr on child)'
        '--scheduler-priority:priority for fifo/rr'
        '--secbits:PR_SET_SECUREBITS mask (names or number)'
        '-s:signal (default TERM)'
        '--signal:signal (default TERM)'
        '-S:start the process'
        '--start:start the process'
        '-a:alternative argv[0]'
        '--startas:alternative argv[0]'
        '--status:query whether the process is running'
        '-2:redirect child stderr (appended)'
        '--stderr:redirect child stderr (appended)'
        '-4:pipe child stderr to CMDs stdin'
        '--stderr-logger:pipe child stderr to CMDs stdin'
        '-0:redirect child stdin'
        '--stdin:redirect child stdin'
        '-1:redirect child stdout (appended)'
        '--stdout:redirect child stdout (appended)'
        '-3:pipe child stdout to CMDs stdin'
        '--stdout-logger:pipe child stdout to CMDs stdin'
        '-K:stop the matching process(es)'
        '--stop:stop the matching process(es)'
        '-t:dry run'
        '--test:dry run'
        '-k:set umask (octal)'
        '--umask:set umask (octal)'
        '-u:match process owner'
        '--user:match process owner'
        '-v:extra diagnostics'
        '--verbose:extra diagnostics'
        '-V:show version'
        '--version:show version'
        '-w:sleep MS after start (readiness fudge)'
        '--wait:sleep MS after start (readiness fudge)'
    )
    case $words[CURRENT-1] in
        -d|--chdir) _files; return ;;
        -r|--chroot) _files; return ;;
        -x|--exec) _files; return ;;
        -p|--pidfile) _files; return ;;
        -a|--startas) _files; return ;;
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

_comp_slinit_start_stop_daemon "$@"
