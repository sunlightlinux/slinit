#compdef slinit-monitor
# zsh completion for slinit-monitor
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-monitor -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_monitor() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-c:Command to execute on state change'
        '--command:Command to execute on state change'
        '-E:Monitor environment changes instead of services'
        '--env:Monitor environment changes instead of services'
        '-e:Exit after first command execution'
        '--exit:Exit after first command execution'
        '-h:Show this help message'
        '--help:Show this help message'
        '-i:Execute command for initial state'
        '--initial:Execute command for initial state'
        '-p:Explicit socket path'
        '--socket-path:Explicit socket path'
        '--str-failed:Custom text for failed (default\: failed)'
        '--str-set:Custom text for set (default\: set)'
        '--str-started:Custom text for started (default\: started)'
        '--str-stopped:Custom text for stopped (default\: stopped)'
        '--str-unset:Custom text for unset (default\: unset)'
        '-s:Monitor system instance'
        '--system:Monitor system instance'
        '-u:Monitor user instance'
        '--user:Monitor user instance'
        '--version:Print the version and exit'
    )
    case $words[CURRENT-1] in
        -p|--socket-path) _files; return ;;
    esac
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_monitor "$@"
