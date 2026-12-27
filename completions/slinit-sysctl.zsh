#compdef slinit-sysctl
# zsh completion for slinit-sysctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-sysctl -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_sysctl() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--cat-config:print the files that would be read, then exit'
        '-h:this help'
        '--help:this help'
        '--inline:the arguments are configuration lines, not files'
        '-p:only keys under KEY (/net/ipv4/conf/eth0); repeatable,'
        '--prefix=:only keys under KEY (/net/ipv4/conf/eth0); repeatable,'
        '--revert=:'
        '--root:prefix DIR onto every hardcoded path (test seam)'
        '--save=:write the settings of FILE... to /run/sysctl.d/NAME.conf,'
        '-s:every failed write is an error (- prefix included)'
        '--strict:every failed write is an error (- prefix included)'
        '--tldr:as --cat-config, without comments and empty lines'
        '-v:print a summary line to stderr; log skipped writes'
        '--verbose:print a summary line to stderr; log skipped writes'
        '--verify:read every value back; one that differs is a failed write'
        '-V:version string'
        '--version:version string'
    )
    case $words[CURRENT-1] in
        --root) _files; return ;;
    esac
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_sysctl "$@"
