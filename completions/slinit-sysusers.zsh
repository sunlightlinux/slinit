#compdef slinit-sysusers
# zsh completion for slinit-sysusers
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-sysusers -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_sysusers() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--cat-config:print the configuration files in effect and exit'
        '--dirs=:comma-separated sysusers.d dirs, lowest precedence first (defaults to /usr/lib+/usr/local/lib+/run+/etc/sysusers.d)'
        '--dry-run:print actions without executing them'
        '--inline:systemd-sysusers form\: the arguments are configuration lines'
        '-n:the same as --dry-run'
        '--replace=:systemd-sysusers form\: the given configuration stands in for this file'
        '--root=:operate on the system under this directory (shadow-utils get --root)'
        '--tldr:as --cat-config, without comments and empty lines'
        '--version:print the version'
    )
    case $words[CURRENT-1] in
        --replace) _files; return ;;
        --root) _files; return ;;
    esac
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_sysusers "$@"
