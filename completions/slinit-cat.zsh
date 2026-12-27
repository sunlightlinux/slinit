#compdef slinit-cat
# zsh completion for slinit-cat
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-cat -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_cat() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-h:Show this help'
        '--help:Show this help'
        '-t:Identifier of the messages (default\: the'
        '--identifier=:Identifier of the messages (default\: the'
        '--level-prefix=:Read "<N>" level prefixes (default yes)'
        '-p:Level of stdout lines\: emerg, alert, crit,'
        '--priority=:Level of stdout lines\: emerg, alert, crit,'
        '--stderr-priority=:Level of stderr lines (default\: --priority)'
        '--version:Show the version'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_cat "$@"
