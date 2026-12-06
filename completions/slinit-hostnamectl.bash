# bash completion for slinit-hostnamectl, hostnamectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-hostnamectl -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

_comp_slinit_hostnamectl() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        COMPREPLY=( $(compgen -W "-h --help -j --json= --no-ask-password --pretty --static --transient --version" -- "$cur") )
        if [[ ${#COMPREPLY[@]} -eq 1 && "${COMPREPLY[0]}" == *= ]]; then
            compopt -o nospace 2>/dev/null
        fi
        return 0
    fi
    verb=
    for ((i=1; i < COMP_CWORD; i++)); do
        case " chassis deployment hostname icon-name location status tags " in
            *" ${COMP_WORDS[i]} "*) verb="${COMP_WORDS[i]}"; break ;;
        esac
    done
    if [ -z "$verb" ]; then
        COMPREPLY=( $(compgen -W "chassis deployment hostname icon-name location status tags" -- "$cur") )
        return 0
    fi
}

complete -F _comp_slinit_hostnamectl slinit-hostnamectl hostnamectl
