# bash completion for slinit-monitor
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-monitor -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

_comp_slinit_monitor() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    case "$prev" in
        -p|--socket-path)
            compopt -o filenames 2>/dev/null
            COMPREPLY=( $(compgen -f -- "$cur") )
            return 0 ;;
    esac
    if [[ "$cur" == -* ]]; then
        COMPREPLY=( $(compgen -W "-c --command -E --env -e --exit -h --help -i --initial -p --socket-path --str-failed --str-set --str-started --str-stopped --str-unset -s --system -u --user" -- "$cur") )
        return 0
    fi
}

complete -o bashdefault -o default -F _comp_slinit_monitor slinit-monitor
