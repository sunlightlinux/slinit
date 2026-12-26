#compdef slinit-systemd-convert
# zsh completion for slinit-systemd-convert
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-systemd-convert -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_systemd_convert() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--dry-run:print what would be written without touching the filesystem'
        '--no-dropins:convert the unit file alone, without its drop-ins'
        '--output-dir=:batch mode\: write one slinit file per input into DIR'
        '--unit-dir=:a unit directory to search for drop-ins, highest priority first; repeatable'
        '--user:convert for the calling users instance (slinit -u), as systemd --user reads the unit\:'
        '--verbose:also print conversion notes to stderr (warnings are always printed)'
        '--version:print the version'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_systemd_convert "$@"
