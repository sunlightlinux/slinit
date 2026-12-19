# bash completion for slinit-localectl, localectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-localectl -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_localectl_words adds those of its arguments that begin with $cur.
_comp_slinit_localectl_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

_comp_slinit_localectl() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        _comp_slinit_localectl_words '-l' '--full' '-h' '--help' '--no-ask-password' '--no-convert' '--no-pager' '--version'
        return 0
    fi
    verb=
    for ((i=1; i < COMP_CWORD; i++)); do
        case " list-keymaps list-locales list-x11-keymap-layouts list-x11-keymap-models list-x11-keymap-options list-x11-keymap-variants set-keymap set-locale set-x11-keymap status " in
            *" ${COMP_WORDS[i]} "*) verb="${COMP_WORDS[i]}"; break ;;
        esac
    done
    if [ -z "$verb" ]; then
        _comp_slinit_localectl_words 'list-keymaps' 'list-locales' 'list-x11-keymap-layouts' 'list-x11-keymap-models' 'list-x11-keymap-options' 'list-x11-keymap-variants' 'set-keymap' 'set-locale' 'set-x11-keymap' 'status'
        return 0
    fi
}

complete -F _comp_slinit_localectl slinit-localectl localectl
