# bash completion for rc-service
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-service -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_rc_service_words adds those of its arguments that begin with $cur.
_comp_rc_service_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

# _comp_rc_service_lines adds each line of its input that begins with $cur, as typed
# or shell-quoted, shell-quoted: what is inserted is the name itself.
_comp_rc_service_lines() {
    local w q
    while IFS= read -r w || [[ -n $w ]]; do
        [[ -n $w ]] || continue
        printf -v q %q "$w"
        [[ $w == "$cur"* || $q == "$cur"* ]] && COMPREPLY+=("$q")
    done
    return 0
}

_comp_rc_service_names() {
    case "$1" in
        service) timeout 2 "${SLINITCTL:-slinitctl}" list 2>/dev/null | sed 's/^\[.*\] //; s/ (.*//' ;;
    esac
}

_comp_rc_service() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        _comp_rc_service_words '-d' '--debug' '-Z' '--dry-run' '-e' '--exists' '-h' '--help' '-c' '--ifcrashed' '-i' '--ifexists' '-I' '--ifinactive' '-N' '--ifnotstarted' '-s' '--ifstarted' '-S' '--ifstopped' '-l' '--list' '-D' '--nodeps' '-r' '--resolve' '--version'
        return 0
    fi
    n=0
    for ((i=1; i < COMP_CWORD; i++)); do
        [[ "${COMP_WORDS[i]}" == -* ]] || n=$((n+1))
    done
    if [ "$n" -eq 0 ]; then
        _comp_rc_service_lines < <(_comp_rc_service_names service)
    elif [ "$n" -eq 1 ]; then
        _comp_rc_service_words 'continue' 'pause' 'reload' 'restart' 'start' 'status' 'stop' 'zap'
    fi
}

complete -F _comp_rc_service rc-service
