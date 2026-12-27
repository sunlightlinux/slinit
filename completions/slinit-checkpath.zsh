#compdef slinit-checkpath
# zsh completion for slinit-checkpath
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-checkpath -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_checkpath() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-D:ensure directory exists and is empty'
        '-F:ensure file exists and truncate'
        '-W:success if path is already writable'
        '-d:ensure directory exists'
        '--directory:ensure directory exists'
        '--directory-truncate:ensure directory exists and is empty'
        '-f:ensure regular file exists'
        '--file:ensure regular file exists'
        '--file-truncate:ensure file exists and truncate'
        '-m:mode (octal, e.g. 0755)'
        '--mode=:mode (octal, e.g. 0755)'
        '-o:owner USER[\:GROUP] (name or numeric)'
        '--owner=:owner USER[\:GROUP] (name or numeric)'
        '-p:ensure named pipe exists'
        '--pipe:ensure named pipe exists'
        '--version:print the version'
        '--writable:success if path is already writable'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_checkpath "$@"
