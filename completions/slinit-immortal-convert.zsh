#compdef slinit-immortal-convert
# zsh completion for slinit-immortal-convert
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-immortal-convert -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_immortal_convert() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--dry-run:print what would be written without touching the filesystem'
        '--output-dir=:batch mode\: write one slinit file per input into DIR (default\: stdout)'
        '--verbose:print per-service conversion notes to stderr'
        '--version:print the version'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_immortal_convert "$@"
