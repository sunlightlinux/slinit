#compdef rc-service
# zsh completion for rc-service
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-service -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_rc_service_names() {
    local -a names
    case $1 in
        service) names=( ${(f)"$(timeout 2 "${SLINITCTL:-slinitctl}" list 2>/dev/null | sed 's/^\[.*\] //; s/ (.*//')"} ) ;;
    esac
    compadd -a names
}

_comp_rc_service() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-d:Accepted, no effect'
        '--debug:Accepted, no effect'
        '-Z:Print the slinitctl command only'
        '--dry-run:Print the slinitctl command only'
        '-e:'
        '--exists:'
        '-h:'
        '--help:'
        '-c:Only if it failed after it had started'
        '--ifcrashed:Only if it failed after it had started'
        '-i:Only if the service exists'
        '--ifexists:Only if the service exists'
        '-I:Never\: slinit has no such state'
        '--ifinactive:Never\: slinit has no such state'
        '-N:Only if it is not started'
        '--ifnotstarted:Only if it is not started'
        '-s:Only if it is started, or crashed'
        '--ifstarted:Only if it is started, or crashed'
        '-S:Only if it is stopped, not crashed'
        '--ifstopped:Only if it is stopped, not crashed'
        '-l:'
        '--list:'
        '-D:Accepted with a warning, no effect'
        '--nodeps:Accepted with a warning, no effect'
        '-r:'
        '--resolve:'
        '--version:'
    )
    verbs=(
        'continue:'
        'pause:'
        'reload:'
        'restart:'
        'start:'
        'status:'
        'stop:'
        'zap:'
    )
    verbnames=( continue pause reload restart start status stop zap )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    n=0
    for w in ${words[2,CURRENT-1]}; do
        [[ $w == -* ]] || (( n++ ))
    done
    if (( n == 0 )); then
        _comp_rc_service_names service
    elif (( n == 1 )); then
        _describe -t commands command verbs
    fi
}

_comp_rc_service "$@"
