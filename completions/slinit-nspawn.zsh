#compdef slinit-nspawn
# zsh completion for slinit-nspawn
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-nspawn -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_nspawn() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-E:short for --setenv'
        '--boot=:path to the container rootfs; required'
        '-h:show help'
        '--help:show help'
        '--hostname=:container UTS hostname (default\: --name)'
        '--init=:init binary inside the container'
        '--machine-dir=:registry directory to write into'
        '--name=:container name (registry key + default hostname); required'
        '--private-network:create CLONE_NEWNET so container has an empty network stack'
        '--setenv=:NAME[=VALUE]\: set an environment variable for the containers init; NAME alone passes on the launchers (repeatable)'
        '--version:print the version'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_nspawn "$@"
