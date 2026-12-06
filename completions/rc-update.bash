# bash completion for rc-update
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-update -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

_comp_rc_update_names() {
    case "$1" in
        service) timeout 2 "${SLINITCTL:-slinitctl}" list 2>/dev/null | sed 's/^\[.*\] //; s/ (.*//' ;;
    esac
}

_comp_rc_update() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        COMPREPLY=( $(compgen -W "" -- "$cur") )
        return 0
    fi
    verb=
    for ((i=1; i < COMP_CWORD; i++)); do
        case " add del show update " in
            *" ${COMP_WORDS[i]} "*) verb="${COMP_WORDS[i]}"; break ;;
        esac
    done
    if [ -z "$verb" ]; then
        COMPREPLY=( $(compgen -W "add del show update" -- "$cur") )
        return 0
    fi
    case "$verb" in
        add|del)
            COMPREPLY=( $(compgen -W "$(_comp_rc_update_names service)" -- "$cur") ) ;;
    esac
}

complete -F _comp_rc_update rc-update
