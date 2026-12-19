# fish completion for slinit-timedatectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-timedatectl -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-timedatectl
    complete -c $__c -f
    complete -c $__c -s P -d 'Equivalent to --value --property=NAME'
    complete -c $__c -l adjust-system-clock -d 'With set-local-rtc: write the RTC in any case'
    complete -c $__c -s h -l help -d 'Show this help'
    complete -c $__c -s j -d 'Shorthand for --json=pretty (TTY) or short'
    complete -c $__c -l json -d 'output (off|pretty|short)'
    complete -c $__c -l no-ask-password -d 'Accepted (no prompt)'
    complete -c $__c -l no-pager -d 'Do not pipe output into a pager'
    complete -c $__c -s p -l property -d 'With show: only the properties of this name'
    complete -c $__c -l value -d 'With show: print only the values'
    complete -c $__c -l version -d 'Show slinit version'
    complete -c $__c -n '__fish_use_subcommand' -a list-timezones -d 'Show known timezones'
    complete -c $__c -n '__fish_use_subcommand' -a set-local-rtc -d 'Control whether RTC is in local time'
    complete -c $__c -n '__fish_use_subcommand' -a set-ntp -d 'Enable/disable network time sync'
    complete -c $__c -n '__fish_use_subcommand' -a set-time -d 'Set system time'
    complete -c $__c -n '__fish_use_subcommand' -a set-timezone -d 'Set system timezone'
    complete -c $__c -n '__fish_use_subcommand' -a show -d 'Show properties as KEY=VALUE'
    complete -c $__c -n '__fish_use_subcommand' -a status -d 'Show current time settings (default)'
end
