# bash completion for slinit-machinectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-machinectl -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_machinectl_words adds those of its arguments that begin with $cur.
_comp_slinit_machinectl_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

_comp_slinit_machinectl() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        _comp_slinit_machinectl_words '--class=' '--root=' '--service=' '--version'
        if [[ ${#COMPREPLY[@]} -eq 1 && "${COMPREPLY[0]}" == *= ]]; then
            compopt -o nospace 2>/dev/null
        fi
        return 0
    fi
    verb=
    for ((i=1; i < COMP_CWORD; i++)); do
        case " list register show status unregister " in
            *" ${COMP_WORDS[i]} "*) verb="${COMP_WORDS[i]}"; break ;;
        esac
    done
    if [ -z "$verb" ]; then
        _comp_slinit_machinectl_words 'list' 'register' 'show' 'status' 'unregister'
        return 0
    fi
}

complete -F _comp_slinit_machinectl slinit-machinectl
