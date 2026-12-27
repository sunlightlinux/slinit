#compdef slinit-detect-virt
# zsh completion for slinit-detect-virt
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-detect-virt -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_detect_virt() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-r:Detect whether this is a chroot (exit status only)'
        '--chroot:Detect whether this is a chroot (exit status only)'
        '-c:Only detect whether this is a container'
        '--container:Only detect whether this is a container'
        '--cvm:Only detect whether this is a confidential VM'
        '-h:Show this help'
        '--help:Show this help'
        '--list:List the ids that can be printed'
        '--list-cvm:List the confidential VM ids that can be printed'
        '--private-users:Detect whether this is a user namespace (exit status only)'
        '-q:Do not print the id'
        '--quiet:Do not print the id'
        '--version:Show the version'
        '-v:Only detect whether this is a VM'
        '--vm:Only detect whether this is a VM'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_detect_virt "$@"
