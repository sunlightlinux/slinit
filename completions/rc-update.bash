# bash completion for rc-update
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-update -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_rc_update_words adds those of its arguments that begin with $cur.
_comp_rc_update_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

# _comp_rc_update_lines adds each line of its input that begins with $cur, as typed
# or shell-quoted, shell-quoted: what is inserted is the name itself.
_comp_rc_update_lines() {
    local w q
    while IFS= read -r w || [[ -n $w ]]; do
        [[ -n $w ]] || continue
        printf -v q %q "$w"
        [[ $w == "$cur"* || $q == "$cur"* ]] && COMPREPLY+=("$q")
    done
    return 0
}

_comp_rc_update_names() {
    case "$1" in
        service) timeout 2 "${SLINITCTL:-slinitctl}" list 2>/dev/null | sed 's/^\[.*\] //; s/ (.*//' ;;
    esac
}

_comp_rc_update() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        _comp_rc_update_words '-h' '--help' '--version'
        return 0
    fi
    verb=
    for ((i=1; i < COMP_CWORD; i++)); do
        case " add del show update " in
            *" ${COMP_WORDS[i]} "*) verb="${COMP_WORDS[i]}"; break ;;
        esac
    done
    if [ -z "$verb" ]; then
        _comp_rc_update_words 'add' 'del' 'show' 'update'
        return 0
    fi
    case "$verb" in
        add|del)
            _comp_rc_update_lines < <(_comp_rc_update_names service) ;;
    esac
}

complete -F _comp_rc_update rc-update
