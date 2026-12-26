#compdef slinit-cgtop
# zsh completion for slinit-cgtop
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-cgtop -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_cgtop() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '--all:include cgroups with zero tasks and zero memory'
        '--delay=:refresh interval'
        '--depth=:max cgroup tree depth (root = 0)'
        '--iterations=:number of refreshes (0 = infinite)'
        '--once:print one delta snapshot and exit (script-friendly)'
        '--sort=:sort column\: cpu | mem | tasks | path'
        '--version:print the version'
    )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    _files
}

_comp_slinit_cgtop "$@"
