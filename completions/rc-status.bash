# bash completion for rc-status
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-status -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_rc_status_words adds those of its arguments that begin with $cur.
_comp_rc_status_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

_comp_rc_status() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        _comp_rc_status_words '-a' '--all' '-h' '--help' '-l' '--list' '-r' '--runlevel' '-s' '--servicelist' '-u' '--unused' '--version'
        return 0
    fi
}

complete -o bashdefault -o default -F _comp_rc_status rc-status
