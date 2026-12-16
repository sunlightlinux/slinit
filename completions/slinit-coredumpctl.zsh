#compdef slinit-coredumpctl
# zsh completion for slinit-coredumpctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-coredumpctl -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_coredumpctl() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-1:show only the most recent crash'
        '--debugger:the debugger for debug (default $SYSTEMD_DEBUGGER, gdb)'
        '-A:'
        '--debugger-arguments:'
        '-F:list the values FIELD (e.g. COREDUMP_EXE) takes'
        '--field:list the values FIELD (e.g. COREDUMP_EXE) takes'
        '--file:read this crash record (repeatable) instead of the storage'
        '-h:show this help'
        '--help:show this help'
        '--json=:list as JSON\: pretty, short or off'
        '-n:show at most the N most recent crashes'
        '--no-legend:do not print the column headers'
        '-o:write the core to FILE'
        '--output:write the core to FILE'
        '-q:no informational messages or permission warning'
        '--quiet:no informational messages or permission warning'
        '-r:newest first'
        '--reverse:newest first'
        '-S:only crashes at or after TIME'
        '--since:only crashes at or after TIME'
        '-U:only crashes at or before TIME'
        '--until:only crashes at or before TIME'
        '--version:print the version'
    )
    verbs=(
        'debug:start gdb on the most recent matching core (alias\: gdb)'
        'dump:write the most recent matching core (-o FILE or stdout)'
        'info:show details of crashes'
        'list:list crashes (default)'
    )
    verbnames=( debug dump info list )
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

_comp_slinit_coredumpctl "$@"
