# bash completion for slinit-supports
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-supports -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

_comp_slinit_supports() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        COMPREPLY=( $(compgen -W "--format= --group-by= -h --help --list-all --list-directives --list-opcodes --list-options --version" -- "$cur") )
        if [[ ${#COMPREPLY[@]} -eq 1 && "${COMPREPLY[0]}" == *= ]]; then
            compopt -o nospace 2>/dev/null
        fi
        return 0
    fi
}

complete -o bashdefault -o default -F _comp_slinit_supports slinit-supports
