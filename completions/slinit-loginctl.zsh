#compdef slinit-loginctl loginctl
# zsh completion for slinit-loginctl, loginctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-loginctl -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_loginctl_names() {
    local -a names
    case $1 in
        seat) names=( ${(f)"$(timeout 2 $words[1] list-seats --no-legend 2>/dev/null | awk '{print $1}')"} ) ;;
        session) names=( ${(f)"$(timeout 2 $words[1] list-sessions --no-legend 2>/dev/null | awk '{print $1}')"} ) ;;
        user) names=( ${(f)"$(timeout 2 $words[1] list-users --no-legend 2>/dev/null | awk '{print $2}')"} ) ;;
    esac
    compadd -a names
}

_comp_slinit_loginctl() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-P:Equivalent to --value --property=NAME'
        '-a:Show all properties, including empty ones'
        '--all:Show all properties, including empty ones'
        '--boot-loader-entry=:Reboot into this entry ("help" lists them)'
        '--boot-loader-menu=:Reboot into the boot loader menu'
        '--check-inhibitors=:yes\: block-weak locks bind root too; no\: as -i'
        '--dry-run:Only say what would be done'
        '--firmware-setup:Reboot into the firmware setup'
        '-h:Show this help'
        '--help:Show this help'
        '-i:Override block inhibitor locks (polkit permitting)'
        '--ignore-inhibitors:Override block inhibitor locks (polkit permitting)'
        '-j:Same as --json=pretty on a terminal, --json=short otherwise'
        '--json=:List as JSON\: pretty, short or off'
        '--kill-whom=:Whom to send signal to (leader or all)'
        '-n:user-status\: end with the users last N journal lines'
        '--lines=:user-status\: end with the users last N journal lines'
        '--no-ask-password:Do not let polkit ask for a password'
        '--no-legend:Do not show the headers and footers'
        '--no-wall:Do not send a wall message'
        '-o:user-status\: the format of those lines, as'
        '--output=:user-status\: the format of those lines, as'
        '-p:Show only properties by this name, or NAME=VALUE'
        '--property=:Show only properties by this name, or NAME=VALUE'
        '--reboot-argument=:The reboot parameter'
        '-s:Which signal to send'
        '--signal=:Which signal to send'
        '--value:When showing properties, only print the value'
        '--version:Show package version'
        '--when=:Schedule the shutdown\: +SPAN, HH\:MM, a date,'
    )
    verbs=(
        'activate:Activate a session'
        'daemon-reload:Reload the login managers configuration'
        'disable-linger:Disable linger state of one or more users'
        'enable-linger:Enable linger state of one or more users'
        'halt:Halt the machine'
        'hibernate:Hibernate the machine to disk'
        'hybrid-sleep:Hibernate and suspend the machine'
        'kexec:Reboot into the kexec-loaded kernel'
        'kill-session:Send signal to processes of a session'
        'kill-user:Send signal to processes of a user'
        'list-seats:List seats'
        'list-users:List users'
        'lock-session:Screen lock one or more sessions'
        'lock-sessions:Screen lock all current sessions'
        'poweroff:Turn off the machine'
        'reboot:Reboot the machine, ARG as the reboot parameter'
        'seat-status:Show seat status'
        'session-status:Show session status'
        'show-seat:Show properties of seats or the manager'
        'show-session:Show properties of sessions or the manager'
        'show-user:Show properties of users or the manager'
        'sleep:Put the machine to sleep the best way it can'
        'suspend:Suspend the machine to memory'
        'suspend-then-hibernate:Suspend, then hibernate after a while'
        'terminate-seat:Terminate all sessions on one or more seats'
        'terminate-session:Terminate one or more sessions'
        'terminate-user:Terminate all sessions of one or more users'
        'unlock-session:Screen unlock one or more sessions'
        'unlock-sessions:Screen unlock all current sessions'
        'user-status:Show user status'
    )
    verbnames=( activate daemon-reload disable-linger enable-linger halt hibernate hybrid-sleep kexec kill-session kill-user list-seats list-users lock-session lock-sessions poweroff reboot seat-status session-status show-seat show-session show-user sleep suspend suspend-then-hibernate terminate-seat terminate-session terminate-user unlock-session unlock-sessions user-status )
    if [[ $PREFIX == -* ]]; then
        _describe -t options option opts
        return
    fi
    for w in ${words[2,CURRENT-1]}; do
        if (( ${verbnames[(Ie)$w]} )); then verb=$w; break; fi
    done
    if [[ -z $verb ]]; then
        _describe -t commands command verbs
        return
    fi
    case $verb in
        seat-status|show-seat|terminate-seat) _comp_slinit_loginctl_names seat ;;
    esac
    case $verb in
        activate|kill-session|lock-session|session-status|show-session|terminate-session|unlock-session) _comp_slinit_loginctl_names session ;;
    esac
    case $verb in
        disable-linger|enable-linger|kill-user|show-user|terminate-user|user-status) _comp_slinit_loginctl_names user ;;
    esac
}

_comp_slinit_loginctl "$@"
