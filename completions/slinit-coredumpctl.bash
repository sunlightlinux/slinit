# bash completion for slinit-coredumpctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-coredumpctl -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_coredumpctl_words adds those of its arguments that begin with $cur.
_comp_slinit_coredumpctl_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

_comp_slinit_coredumpctl() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        _comp_slinit_coredumpctl_words '-1' '--debugger' '-A' '--debugger-arguments' '-F' '--field' '--file' '-h' '--help' '--json=' '-n' '--no-legend' '-o' '--output' '-q' '--quiet' '-r' '--reverse' '-S' '--since' '-U' '--until' '--version'
        if [[ ${#COMPREPLY[@]} -eq 1 && "${COMPREPLY[0]}" == *= ]]; then
            compopt -o nospace 2>/dev/null
        fi
        return 0
    fi
    verb=
    for ((i=1; i < COMP_CWORD; i++)); do
        case " debug dump info list " in
            *" ${COMP_WORDS[i]} "*) verb="${COMP_WORDS[i]}"; break ;;
        esac
    done
    if [ -z "$verb" ]; then
        _comp_slinit_coredumpctl_words 'debug' 'dump' 'info' 'list'
        return 0
    fi
}

complete -F _comp_slinit_coredumpctl slinit-coredumpctl
