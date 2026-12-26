#compdef slinit-check
# zsh completion for slinit-check
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-check -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_check_names() {
    local -a names
    case $1 in
        service) names=( ${(f)"$(timeout 2 "${SLINITCTL:-slinitctl}" list 2>/dev/null | sed 's/^\[.*\] //; s/ (.*//')"} ) ;;
    esac
    compadd -a names
}

_comp_slinit_check() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-e:Load environment variables from file'
        '--env-file:Load environment variables from file'
        '-h:Show this help message'
        '--help:Show this help message'
        '-n:Query running daemon for service dirs and env'
        '--online:Query running daemon for service dirs and env'
        '-d:Service directory to search (can be repeated)'
        '--services-dir:Service directory to search (can be repeated)'
        '-p:Socket path for online mode'
        '--socket-path:Socket path for online mode'
        '-s:Use system service directories'
        '--system:Use system service directories'
        '-u:Use user service directories'
        '--user:Use user service directories'
        '--version:Print the version and exit'
    )
    case $words[CURRENT-1] in
        -e|--env-file) _files; return ;;
        -d|--services-dir) _files; return ;;
        -p|--socket-path) _files; return ;;
    esac
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _comp_slinit_check_names service
}

_comp_slinit_check "$@"
