# bash completion for rc-service
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-service -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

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
        COMPREPLY=( $(compgen -W "-e --exists -l --list -r --resolve" -- "$cur") )
        return 0
    fi
    n=0
    for ((i=1; i < COMP_CWORD; i++)); do
        [[ "${COMP_WORDS[i]}" == -* ]] || n=$((n+1))
    done
    if [ "$n" -eq 0 ]; then
        COMPREPLY=( $(compgen -W "$(_comp_rc_service_names service)" -- "$cur") )
    elif [ "$n" -eq 1 ]; then
        COMPREPLY=( $(compgen -W "continue pause reload restart start status stop zap" -- "$cur") )
    fi
}

complete -F _comp_rc_service rc-service
