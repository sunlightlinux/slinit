#compdef slinit-timedatectl
# zsh completion for slinit-timedatectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-timedatectl -run TestShippedCompletionsAreCurrent
# Place in a directory in your $fpath, or source directly.

_comp_slinit_timedatectl() {
    local -a opts verbs verbnames
    local verb w n
    opts=(
        '-P:Equivalent to --value --property=NAME'
        '--adjust-system-clock:With set-local-rtc\: write the RTC in any case'
        '-h:Show this help'
        '--help:Show this help'
        '-j:Shorthand for --json=pretty (TTY) or short'
        '--json=:output (off|pretty|short)'
        '--no-ask-password:Accepted (no prompt)'
        '--no-pager:Do not pipe output into a pager'
        '-p:With show\: only the properties of this name'
        '--property=:With show\: only the properties of this name'
        '--value:With show\: print only the values'
        '--version:Show slinit version'
    )
    verbs=(
        'list-timezones:Show known timezones'
        'set-local-rtc:Control whether RTC is in local time'
        'set-ntp:Enable/disable network time sync'
        'set-time:Set system time'
        'set-timezone:Set system timezone'
        'show:Show properties as KEY=VALUE'
        'status:Show current time settings (default)'
    )
    verbnames=( list-timezones set-local-rtc set-ntp set-time set-timezone show status )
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
}

_comp_slinit_timedatectl "$@"
