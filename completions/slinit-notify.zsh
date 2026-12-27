#compdef slinit-notify
# zsh completion for slinit-notify
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-notify -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_notify() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--booted:exit 0 if the system runs systemd (never, under slinit)'
        '--exec:after the message, run the command that follows ";"'
        '--fd=:pass descriptor N to the fd store (FDSTORE=1); repeatable'
        '--fdname=:name for the --fd descriptors (FDNAME=)'
        '--fdstore-wipe=:remove the stored descriptors whose names match'
        '--help:show this help'
        '--no-block:return once sent, without waiting for the manager'
        '--pid=:the services main pid (MAINPID=); parent by default'
        '--ready:the service is ready (READY=1)'
        '--reloading:the service is reloading (RELOADING=1)'
        '--status=:a status line (STATUS=TEXT)'
        '--stopping:the service is stopping (STOPPING=1)'
        '--version:print the version'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_notify "$@"
