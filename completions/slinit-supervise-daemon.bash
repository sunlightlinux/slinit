# bash completion for slinit-supervise-daemon
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-supervise-daemon -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_supervise_daemon_words adds those of its arguments that begin with $cur.
_comp_slinit_supervise_daemon_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

_comp_slinit_supervise_daemon() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    case "$prev" in
        -d|--chdir)
            compopt -o filenames 2>/dev/null
            mapfile -t COMPREPLY < <(compgen -f -- "$cur")
            return 0 ;;
        -r|--chroot)
            compopt -o filenames 2>/dev/null
            mapfile -t COMPREPLY < <(compgen -f -- "$cur")
            return 0 ;;
        -x|--exec)
            compopt -o filenames 2>/dev/null
            mapfile -t COMPREPLY < <(compgen -f -- "$cur")
            return 0 ;;
        -p|--pidfile)
            compopt -o filenames 2>/dev/null
            mapfile -t COMPREPLY < <(compgen -f -- "$cur")
            return 0 ;;
        -2|--stderr)
            compopt -o filenames 2>/dev/null
            mapfile -t COMPREPLY < <(compgen -f -- "$cur")
            return 0 ;;
        -0|--stdin)
            compopt -o filenames 2>/dev/null
            mapfile -t COMPREPLY < <(compgen -f -- "$cur")
            return 0 ;;
        -1|--stdout)
            compopt -o filenames 2>/dev/null
            mapfile -t COMPREPLY < <(compgen -f -- "$cur")
            return 0 ;;
    esac
    if [[ "$cur" == -* ]]; then
        _comp_slinit_supervise_daemon_words '--capabilities' '-d' '--chdir' '-r' '--chroot' '-e' '--env' '-x' '--exec' '-g' '--group' '-A' '--healthcheck-delay' '-a' '--healthcheck-timer' '-h' '--help' '-I' '--ionice' '-N' '--nicelevel' '--no-new-privs' '--notify' '--oom-score-adj' '-p' '--pidfile' '-D' '--respawn-delay' '--respawn-delay-cap' '--respawn-delay-step' '-m' '--respawn-max' '-P' '--respawn-period' '-R' '--retry' '--secbits' '-s' '--signal' '-S' '--start' '-2' '--stderr' '--stderr-logger' '-0' '--stdin' '-1' '--stdout' '--stdout-logger' '-K' '--stop' '-k' '--umask' '-u' '--user' '-v' '--verbose' '-V' '--version'
        return 0
    fi
}

complete -o bashdefault -o default -F _comp_slinit_supervise_daemon slinit-supervise-daemon
