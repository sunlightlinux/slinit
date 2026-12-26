#compdef slinit-runit-convert
# zsh completion for slinit-runit-convert
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-runit-convert -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_runit_convert() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--dry-run:print what would be written without touching the filesystem'
        '--enable-map:check /var/service/<name> symlink and suggest `slinitctl enable` for enabled runit svcs'
        '--output-dir=:batch mode\: write one slinit file per input into DIR (default\: stdout single file)'
        '--verbose:also print conversion notes to stderr (warnings are always printed)'
        '--version:print the version'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_runit_convert "$@"
