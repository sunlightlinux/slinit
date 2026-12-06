# bash completion for rc-status
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-status -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

_comp_rc_status() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        COMPREPLY=( $(compgen -W "-a --all -l --list -r --runlevel -s --servicelist" -- "$cur") )
        return 0
    fi
}

complete -o bashdefault -o default -F _comp_rc_status rc-status
