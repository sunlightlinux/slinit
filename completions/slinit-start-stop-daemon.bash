# bash completion for slinit-start-stop-daemon
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-start-stop-daemon -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_start_stop_daemon_words adds those of its arguments that begin with $cur.
_comp_slinit_start_stop_daemon_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

_comp_slinit_start_stop_daemon() {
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
        -a|--startas)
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
        _comp_slinit_start_stop_daemon_words '-b' '--background' '--capabilities' '-d' '--chdir' '-r' '--chroot' '-c' '--chuid' '-e' '--env' '-x' '--exec' '-g' '--group' '-h' '--help' '-i' '--interpreted' '-I' '--ionice' '-m' '--make-pidfile' '-n' '--name' '-N' '--nicelevel' '--no-new-privs' '--notify' '-o' '--oknodo' '--oom-score-adj' '-p' '--pidfile' '-P' '--progress' '-q' '--quiet' '-R' '--retry' '--scheduler' '--scheduler-priority' '--secbits' '-s' '--signal' '-S' '--start' '-a' '--startas' '--status' '-2' '--stderr' '-4' '--stderr-logger' '-0' '--stdin' '-1' '--stdout' '-3' '--stdout-logger' '-K' '--stop' '-t' '--test' '-k' '--umask' '-u' '--user' '-v' '--verbose' '-V' '--version' '-w' '--wait'
        return 0
    fi
}

complete -o bashdefault -o default -F _comp_slinit_start_stop_daemon slinit-start-stop-daemon
