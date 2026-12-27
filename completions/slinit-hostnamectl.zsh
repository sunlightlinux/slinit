#compdef slinit-hostnamectl hostnamectl
# zsh completion for slinit-hostnamectl, hostnamectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-hostnamectl -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_hostnamectl() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--apply:With tags\: apply the machine-tags.d/ files'
        '-h:Show this help'
        '--help:Show this help'
        '-j:Equivalent to --json=pretty on TTY, else --json=short'
        '--json=:Output as JSON (off|pretty|short)'
        '--no-ask-password:Do not prompt for password (accepted, no-op)'
        '--pretty:Only set, or print, the pretty hostname'
        '--static:Only set, or print, the static hostname'
        '--transient:Only set, or print, the transient hostname'
        '--version:Show package version'
    )
    verbs=(
        'chassis:Get/set chassis type for host'
        'deployment:Get/set deployment environment for host'
        'hostname:Get/set system hostname'
        'icon-name:Get/set icon name for host'
        'location:Get/set location for host'
        'status:Show current hostname settings'
        'tags:Get/set machine tags (+TAG adds, -TAG removes)'
    )
    verbnames=( chassis deployment hostname icon-name location status tags )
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

_comp_slinit_hostnamectl "$@"
