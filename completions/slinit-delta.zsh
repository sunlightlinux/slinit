#compdef slinit-delta
# zsh completion for slinit-delta
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-delta -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_delta() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--diff=:Show a diff when overridden files differ'
        '-h:Show this help'
        '--help:Show this help'
        '--no-pager:Do not pipe output into a pager'
        '-t:Only display a selected set of override types'
        '--type=:Only display a selected set of override types'
        '--version:Show package version'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_delta "$@"
