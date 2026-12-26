#compdef slinit-machinectl
# zsh completion for slinit-machinectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-machinectl -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_machinectl() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--class=:informational class tag (container/vm/namespace/chroot)'
        '--root=:container rootfs as visible from the host (else /proc/PID/root)'
        '--service=:slinit service that owns this container'
        '--version:print the version'
    )
    verbs=(
        'list:List every registered machine + liveness'
        'register:Register a container in /run/slinit/machines/'
        'show:Print the raw registry file for scripting'
        'status:Show one machines fields + liveness'
        'unregister:Remove a machines registry entry'
    )
    verbnames=( list register show status unregister )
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
}

_comp_slinit_machinectl "$@"
