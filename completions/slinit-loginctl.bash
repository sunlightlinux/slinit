# bash completion for slinit-loginctl, loginctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-loginctl -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

_comp_slinit_loginctl_names() {
    case "$1" in
        seat) timeout 2 "${COMP_WORDS[0]}" list-seats --no-legend 2>/dev/null | awk '{print $1}' ;;
        session) timeout 2 "${COMP_WORDS[0]}" list-sessions --no-legend 2>/dev/null | awk '{print $1}' ;;
        user) timeout 2 "${COMP_WORDS[0]}" list-users --no-legend 2>/dev/null | awk '{print $2}' ;;
    esac
}

_comp_slinit_loginctl() {
    local cur prev verb i n
    COMPREPLY=()
    cur="${COMP_WORDS[COMP_CWORD]}"
    prev="${COMP_WORDS[COMP_CWORD-1]}"
    if [[ "$cur" == -* ]]; then
        COMPREPLY=( $(compgen -W "-P -a --all --boot-loader-entry= --boot-loader-menu= --check-inhibitors= --dry-run --firmware-setup -h --help -i --ignore-inhibitors -j --json= --kill-whom= --no-ask-password --no-legend --no-wall -p --property= --reboot-argument= -s --signal= --value --version --when=" -- "$cur") )
        if [[ ${#COMPREPLY[@]} -eq 1 && "${COMPREPLY[0]}" == *= ]]; then
            compopt -o nospace 2>/dev/null
        fi
        return 0
    fi
    verb=
    for ((i=1; i < COMP_CWORD; i++)); do
        case " activate daemon-reload disable-linger enable-linger halt hibernate hybrid-sleep kexec kill-session kill-user list-seats list-sessions list-users lock-session lock-sessions poweroff reboot seat-status session-status show-seat show-session show-user sleep suspend suspend-then-hibernate terminate-seat terminate-session terminate-user unlock-session unlock-sessions user-status " in
            *" ${COMP_WORDS[i]} "*) verb="${COMP_WORDS[i]}"; break ;;
        esac
    done
    if [ -z "$verb" ]; then
        COMPREPLY=( $(compgen -W "activate daemon-reload disable-linger enable-linger halt hibernate hybrid-sleep kexec kill-session kill-user list-seats list-sessions list-users lock-session lock-sessions poweroff reboot seat-status session-status show-seat show-session show-user sleep suspend suspend-then-hibernate terminate-seat terminate-session terminate-user unlock-session unlock-sessions user-status" -- "$cur") )
        return 0
    fi
    case "$verb" in
        seat-status|show-seat|terminate-seat)
            COMPREPLY=( $(compgen -W "$(_comp_slinit_loginctl_names seat)" -- "$cur") ) ;;
    esac
    case "$verb" in
        activate|kill-session|lock-session|session-status|show-session|terminate-session|unlock-session)
            COMPREPLY=( $(compgen -W "$(_comp_slinit_loginctl_names session)" -- "$cur") ) ;;
    esac
    case "$verb" in
        disable-linger|enable-linger|kill-user|show-user|terminate-user|user-status)
            COMPREPLY=( $(compgen -W "$(_comp_slinit_loginctl_names user)" -- "$cur") ) ;;
    esac
}

complete -F _comp_slinit_loginctl slinit-loginctl loginctl
