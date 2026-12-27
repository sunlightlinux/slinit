# bash completion for slinit-cat
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-cat -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_cat_words adds those of its arguments that begin with $cur.
_comp_slinit_cat_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

_comp_slinit_cat() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        _comp_slinit_cat_words '-h' '--help' '-t' '--identifier=' '--level-prefix=' '-p' '--priority=' '--stderr-priority=' '--version'
        if [[ ${#COMPREPLY[@]} -eq 1 && "${COMPREPLY[0]}" == *= ]]; then
            compopt -o nospace 2>/dev/null
        fi
        return 0
    fi
}

complete -o bashdefault -o default -F _comp_slinit_cat slinit-cat
