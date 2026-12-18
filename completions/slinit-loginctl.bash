# bash completion for slinit-loginctl, loginctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-loginctl -run TestShippedCompletionsAreCurrent
# Source this file, or place it in the bash-completion directory.

# _comp_slinit_loginctl_words adds those of its arguments that begin with $cur.
_comp_slinit_loginctl_words() {
    local w
    for w in "$@"; do
        [[ $w == "$cur"* ]] && COMPREPLY+=("$w")
    done
    return 0
}

# _comp_slinit_loginctl_lines adds each line of its input that begins with $cur, as typed
# or shell-quoted, shell-quoted: what is inserted is the name itself.
_comp_slinit_loginctl_lines() {
    local w q
    while IFS= read -r w || [[ -n $w ]]; do
        [[ -n $w ]] || continue
        printf -v q %q "$w"
        [[ $w == "$cur"* || $q == "$cur"* ]] && COMPREPLY+=("$q")
    done
    return 0
}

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
        _comp_slinit_loginctl_words '-P' '-a' '--all' '--boot-loader-entry=' '--boot-loader-menu=' '--check-inhibitors=' '--dry-run' '--firmware-setup' '-h' '--help' '-i' '--ignore-inhibitors' '-j' '--json=' '--kill-whom=' '-n' '--lines=' '--no-ask-password' '--no-legend' '--no-wall' '-o' '--output=' '-p' '--property=' '--reboot-argument=' '-s' '--signal=' '--value' '--version' '--when='
        if [[ ${#COMPREPLY[@]} -eq 1 && "${COMPREPLY[0]}" == *= ]]; then
            compopt -o nospace 2>/dev/null
        fi
        return 0
    fi
    verb=
    for ((i=1; i < COMP_CWORD; i++)); do
        case " activate daemon-reload disable-linger enable-linger halt hibernate hybrid-sleep kexec kill-session kill-user list-seats list-users lock-session lock-sessions poweroff reboot seat-status session-status show-seat show-session show-user sleep suspend suspend-then-hibernate terminate-seat terminate-session terminate-user unlock-session unlock-sessions user-status " in
            *" ${COMP_WORDS[i]} "*) verb="${COMP_WORDS[i]}"; break ;;
        esac
    done
    if [ -z "$verb" ]; then
        _comp_slinit_loginctl_words 'activate' 'daemon-reload' 'disable-linger' 'enable-linger' 'halt' 'hibernate' 'hybrid-sleep' 'kexec' 'kill-session' 'kill-user' 'list-seats' 'list-users' 'lock-session' 'lock-sessions' 'poweroff' 'reboot' 'seat-status' 'session-status' 'show-seat' 'show-session' 'show-user' 'sleep' 'suspend' 'suspend-then-hibernate' 'terminate-seat' 'terminate-session' 'terminate-user' 'unlock-session' 'unlock-sessions' 'user-status'
        return 0
    fi
    case "$verb" in
        seat-status|show-seat|terminate-seat)
            _comp_slinit_loginctl_lines < <(_comp_slinit_loginctl_names seat) ;;
    esac
    case "$verb" in
        activate|kill-session|lock-session|session-status|show-session|terminate-session|unlock-session)
            _comp_slinit_loginctl_lines < <(_comp_slinit_loginctl_names session) ;;
    esac
    case "$verb" in
        disable-linger|enable-linger|kill-user|show-user|terminate-user|user-status)
            _comp_slinit_loginctl_lines < <(_comp_slinit_loginctl_names user) ;;
    esac
}

complete -F _comp_slinit_loginctl slinit-loginctl loginctl
