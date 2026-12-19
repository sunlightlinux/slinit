# bash completion for slinit-timedatectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-timedatectl -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_timedatectl_words adds those of its arguments that begin with $cur.
_comp_slinit_timedatectl_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

_comp_slinit_timedatectl() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        _comp_slinit_timedatectl_words '-P' '--adjust-system-clock' '-h' '--help' '-j' '--json=' '--no-ask-password' '--no-pager' '-p' '--property=' '--value' '--version'
        if [[ ${#COMPREPLY[@]} -eq 1 && "${COMPREPLY[0]}" == *= ]]; then
            compopt -o nospace 2>/dev/null
        fi
        return 0
    fi
    verb=
    for ((i=1; i < COMP_CWORD; i++)); do
        case " list-timezones set-local-rtc set-ntp set-time set-timezone show status " in
            *" ${COMP_WORDS[i]} "*) verb="${COMP_WORDS[i]}"; break ;;
        esac
    done
    if [ -z "$verb" ]; then
        _comp_slinit_timedatectl_words 'list-timezones' 'set-local-rtc' 'set-ntp' 'set-time' 'set-timezone' 'show' 'status'
        return 0
    fi
}

complete -F _comp_slinit_timedatectl slinit-timedatectl
