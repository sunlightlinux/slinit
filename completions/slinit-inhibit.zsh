#compdef slinit-inhibit
# zsh completion for slinit-inhibit
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-inhibit -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_inhibit() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-h:Show this help'
        '--help:Show this help'
        '--json=:Print --list as JSON\: pretty, short or off'
        '--list:List the active inhibitor locks'
        '--mode=:block, block-weak or delay (default block)'
        '--no-legend:Do not print the header and footer of --list'
        '--signal=:With --mode=delay, send SIGNAL to COMMAND when the'
        '--version:Show the version'
        '--what=:Colon-separated list of what to inhibit\: shutdown,'
        '--who=:Who is taking the lock (default\: the command line)'
        '--why=:Why the lock is taken (default "Unknown reason")'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_inhibit "$@"
