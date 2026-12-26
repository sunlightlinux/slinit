# bash completion for slinit-check
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-check -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_check_words adds those of its arguments that begin with $cur.
_comp_slinit_check_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

# _comp_slinit_check_lines adds each line of its input that begins with $cur, as typed
# or shell-quoted, shell-quoted: what is inserted is the name itself.
_comp_slinit_check_lines() {
    local w q
    while IFS= read -r w || [[ -n $w ]]; do
        [[ -n $w ]] || continue
        printf -v q %q "$w"
        [[ $w == "$cur"* || $q == "$cur"* ]] && COMPREPLY+=("$q")
    done
    return 0
}

_comp_slinit_check_names() {
    case "$1" in
        service) timeout 2 "${SLINITCTL:-slinitctl}" list 2>/dev/null | sed 's/^\[.*\] //; s/ (.*//' ;;
    esac
}

_comp_slinit_check() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    case "$prev" in
        -e|--env-file)
            compopt -o filenames 2>/dev/null
            mapfile -t COMPREPLY < <(compgen -f -- "$cur")
            return 0 ;;
        -d|--services-dir)
            compopt -o filenames 2>/dev/null
            mapfile -t COMPREPLY < <(compgen -f -- "$cur")
            return 0 ;;
        -p|--socket-path)
            compopt -o filenames 2>/dev/null
            mapfile -t COMPREPLY < <(compgen -f -- "$cur")
            return 0 ;;
    esac
    if [[ "$cur" == -* ]]; then
        _comp_slinit_check_words '-e' '--env-file' '-h' '--help' '-n' '--online' '-d' '--services-dir' '-p' '--socket-path' '-s' '--system' '-u' '--user' '--version'
        return 0
    fi
    _comp_slinit_check_lines < <(_comp_slinit_check_names service)
}

complete -F _comp_slinit_check slinit-check
