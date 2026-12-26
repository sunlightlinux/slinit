#compdef slinit-openrc-convert
# zsh completion for slinit-openrc-convert
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-openrc-convert -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_openrc_convert() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--dry-run:print what would be written without touching the filesystem'
        '--enable-map:suggest `slinitctl enable` for scripts symlinked from /etc/runlevels/*'
        '--output-dir=:batch mode\: write one slinit file per input into DIR'
        '--verbose:also print conversion notes to stderr (warnings are always printed)'
        '--version:print the version'
        '--wrapper=:invocation prefix for the fallback (custom start/stop) path; must run the init.d script when appended with `<script> start`'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_openrc_convert "$@"
