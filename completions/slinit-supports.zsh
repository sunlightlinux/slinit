#compdef slinit-supports
# zsh completion for slinit-supports
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-supports -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_supports() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--format=:Output format\: text (default) | json | markdown'
        '--group-by=:Group list output by source, category, or kind'
        '-h:Show this help'
        '--help:Show this help'
        '--list-all:List everything (directives + opcodes + options)'
        '--list-directives:List every directive slinits parser accepts'
        '--list-opcodes:List every control-protocol opcode'
        '--list-options:List every value valid under options\:'
        '--version:Print version and exit'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_supports "$@"
