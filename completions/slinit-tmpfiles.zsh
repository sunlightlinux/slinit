#compdef slinit-tmpfiles
# zsh completion for slinit-tmpfiles
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-tmpfiles -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_tmpfiles() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-E:skip paths under /dev, /proc, /run and /sys'
        '--boot:with --create, also apply the lines marked !'
        '--cat-config:print the configuration files in effect and exit'
        '--clean:systemd-tmpfiles form\: remove what is older than a lines Age below its directory'
        '--create:systemd-tmpfiles form\: create and adjust (lines marked ! only with --boot)'
        '--dirs=:comma-separated tmpfiles.d directories, lowest precedence first (defaults to /usr/lib+/usr/local/lib+/run+/etc/tmpfiles.d)'
        '--dry-run:print actions without applying them'
        '--exclude-prefix=:skip paths under this prefix (repeatable)'
        '--graceful:leave out an owner that does not exist instead of failing the line'
        '--inline:the arguments are configuration lines'
        '-n:the same as --dry-run'
        '--prefix=:only paths under this prefix (repeatable)'
        '--purge:systemd-tmpfiles form\: remove what the lines marked $ create; needs a configuration file named'
        '--remove:systemd-tmpfiles form\: remove (r, R) and empty D directories (lines marked ! only with --boot)'
        '--replace=:read all configuration, what is given standing in for this file'
        '--tldr:as --cat-config, without comments and empty lines'
        '--version:print the version'
    )
    case $words[CURRENT-1] in
        --replace) _files; return ;;
    esac
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_tmpfiles "$@"
