#compdef rc-status
# zsh completion for rc-status
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-status -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_rc_status() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-a:Same as no args'
        '--all:Same as no args'
        '-h:Show this help'
        '--help:Show this help'
        '-l:List known runlevel names'
        '--list:List known runlevel names'
        '-r:Print current runlevel'
        '--runlevel:Print current runlevel'
        '-s:Same as no args'
        '--servicelist:Same as no args'
        '-u:List services in no runlevel'
        '--unused:List services in no runlevel'
        '--version:Print the version'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_rc_status "$@"
