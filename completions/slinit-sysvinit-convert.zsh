#compdef slinit-sysvinit-convert
# zsh completion for slinit-sysvinit-convert
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-sysvinit-convert -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_sysvinit_convert() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--dialect=:inittab dialect\: sysvinit, busybox, or auto'
        '--dry-run:print what would be written without touching the filesystem'
        '--output-dir=:write one slinit file per entry into DIR (default\: stdout)'
        '--verbose:print per-entry notes to stderr'
        '--version:print the version'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_sysvinit_convert "$@"
