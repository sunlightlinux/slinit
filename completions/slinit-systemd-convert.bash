# bash completion for slinit-systemd-convert
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-systemd-convert -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_systemd_convert_words adds those of its arguments that begin with $cur.
_comp_slinit_systemd_convert_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

_comp_slinit_systemd_convert() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        _comp_slinit_systemd_convert_words '--dry-run' '--no-dropins' '--output-dir=' '--unit-dir=' '--user' '--verbose' '--version'
        if [[ ${#COMPREPLY[@]} -eq 1 && "${COMPREPLY[0]}" == *= ]]; then
            compopt -o nospace 2>/dev/null
        fi
        return 0
    fi
}

complete -o bashdefault -o default -F _comp_slinit_systemd_convert slinit-systemd-convert
