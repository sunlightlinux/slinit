# bash completion for slinit-detect-virt
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-detect-virt -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_detect_virt_words adds those of its arguments that begin with $cur.
_comp_slinit_detect_virt_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

_comp_slinit_detect_virt() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        _comp_slinit_detect_virt_words '-r' '--chroot' '-c' '--container' '--cvm' '-h' '--help' '--list' '--list-cvm' '--private-users' '-q' '--quiet' '--version' '-v' '--vm'
        return 0
    fi
}

complete -o bashdefault -o default -F _comp_slinit_detect_virt slinit-detect-virt
