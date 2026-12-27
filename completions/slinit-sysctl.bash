# bash completion for slinit-sysctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-sysctl -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_sysctl_words adds those of its arguments that begin with $cur.
_comp_slinit_sysctl_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

_comp_slinit_sysctl() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    case "$prev" in
        --root)
            compopt -o filenames 2>/dev/null
            mapfile -t COMPREPLY < <(compgen -f -- "$cur")
            return 0 ;;
    esac
    if [[ "$cur" == -* ]]; then
        _comp_slinit_sysctl_words '--cat-config' '-h' '--help' '--inline' '-p' '--prefix=' '--revert=' '--root' '--save=' '-s' '--strict' '--tldr' '-v' '--verbose' '--verify' '-V' '--version'
        if [[ ${#COMPREPLY[@]} -eq 1 && "${COMPREPLY[0]}" == *= ]]; then
            compopt -o nospace 2>/dev/null
        fi
        return 0
    fi
}

complete -o bashdefault -o default -F _comp_slinit_sysctl slinit-sysctl
