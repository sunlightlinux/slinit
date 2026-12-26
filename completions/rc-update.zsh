#compdef rc-update
# zsh completion for rc-update
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-update -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_rc_update_names() {
    local -a names
    case $1 in
        service) names=( ${(f)"$(timeout 2 "${SLINITCTL:-slinitctl}" list 2>/dev/null | sed 's/^\[.*\] //; s/ (.*//')"} ) ;;
    esac
    compadd -a names
}

_comp_rc_update() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-h:Show this help'
        '--help:Show this help'
        '--version:Print the version'
    )
    verbs=(
        'add:Register service in the runlevels'
        'del:Remove service from the runlevels'
        'show:List services in runlevel'
        'update:No-op (slinit has no dep cache)'
    )
    verbnames=( add del show update )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    for w in ${words[2,CURRENT-1]}; do
        if (( ${verbnames[(Ie)$w]} )); then verb=$w; break; fi
    done
    if [[ -z $verb ]]; then
        _describe -t commands command verbs
        return
    fi
    case $verb in
        add|del) _comp_rc_update_names service ;;
    esac
}

_comp_rc_update "$@"
