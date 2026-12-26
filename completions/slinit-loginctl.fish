# fish completion for slinit-loginctl, loginctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-loginctl -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

function __comp_slinit_loginctl_names
    switch $argv[1]
        case seat
            set -l tool (commandline -opc)[1]
            timeout 2 $tool list-seats --no-legend 2>/dev/null | awk '{print $1}'
        case session
            set -l tool (commandline -opc)[1]
            timeout 2 $tool list-sessions --no-legend 2>/dev/null | awk '{print $1}'
        case user
            set -l tool (commandline -opc)[1]
            timeout 2 $tool list-users --no-legend 2>/dev/null | awk '{print $2}'
    end
end

for __c in slinit-loginctl loginctl
    complete -c $__c -f
    complete -c $__c -s P -d 'Equivalent to --value --property=NAME'
    complete -c $__c -s a -l all -d 'Show all properties, including empty ones'
    complete -c $__c -l boot-loader-entry -d 'Reboot into this entry ("help" lists them)'
    complete -c $__c -l boot-loader-menu -d 'Reboot into the boot loader menu'
    complete -c $__c -l check-inhibitors -d 'yes: block-weak locks bind root too; no: as -i'
    complete -c $__c -l dry-run -d 'Only say what would be done'
    complete -c $__c -l firmware-setup -d 'Reboot into the firmware setup'
    complete -c $__c -s h -l help -d 'Show this help'
    complete -c $__c -s i -l ignore-inhibitors -d 'Override block inhibitor locks (polkit permitting)'
    complete -c $__c -s j -d 'Same as --json=pretty on a terminal, --json=short otherwise'
    complete -c $__c -l json -d 'List as JSON: pretty, short or off'
    complete -c $__c -l kill-whom -d 'Whom to send signal to (leader or all)'
    complete -c $__c -s n -l lines -d 'user-status: end with the users last N journal lines'
    complete -c $__c -l no-ask-password -d 'Do not let polkit ask for a password'
    complete -c $__c -l no-legend -d 'Do not show the headers and footers'
    complete -c $__c -l no-wall -d 'Do not send a wall message'
    complete -c $__c -s o -l output -d 'user-status: the format of those lines, as'
    complete -c $__c -s p -l property -d 'Show only properties by this name, or NAME=VALUE'
    complete -c $__c -l reboot-argument -d 'The reboot parameter'
    complete -c $__c -s s -l signal -d 'Which signal to send'
    complete -c $__c -l value -d 'When showing properties, only print the value'
    complete -c $__c -l version -d 'Show package version'
    complete -c $__c -l when -d 'Schedule the shutdown: +SPAN, HH:MM, a date,'
    complete -c $__c -n '__fish_use_subcommand' -a activate -d 'Activate a session'
    complete -c $__c -n '__fish_use_subcommand' -a daemon-reload -d 'Reload the login managers configuration'
    complete -c $__c -n '__fish_use_subcommand' -a disable-linger -d 'Disable linger state of one or more users'
    complete -c $__c -n '__fish_use_subcommand' -a enable-linger -d 'Enable linger state of one or more users'
    complete -c $__c -n '__fish_use_subcommand' -a halt -d 'Halt the machine'
    complete -c $__c -n '__fish_use_subcommand' -a hibernate -d 'Hibernate the machine to disk'
    complete -c $__c -n '__fish_use_subcommand' -a hybrid-sleep -d 'Hibernate and suspend the machine'
    complete -c $__c -n '__fish_use_subcommand' -a kexec -d 'Reboot into the kexec-loaded kernel'
    complete -c $__c -n '__fish_use_subcommand' -a kill-session -d 'Send signal to processes of a session'
    complete -c $__c -n '__fish_use_subcommand' -a kill-user -d 'Send signal to processes of a user'
    complete -c $__c -n '__fish_use_subcommand' -a list-seats -d 'List seats'
    complete -c $__c -n '__fish_use_subcommand' -a list-users -d 'List users'
    complete -c $__c -n '__fish_use_subcommand' -a lock-session -d 'Screen lock one or more sessions'
    complete -c $__c -n '__fish_use_subcommand' -a lock-sessions -d 'Screen lock all current sessions'
    complete -c $__c -n '__fish_use_subcommand' -a poweroff -d 'Turn off the machine'
    complete -c $__c -n '__fish_use_subcommand' -a reboot -d 'Reboot the machine, ARG as the reboot parameter'
    complete -c $__c -n '__fish_use_subcommand' -a seat-status -d 'Show seat status'
    complete -c $__c -n '__fish_use_subcommand' -a session-status -d 'Show session status'
    complete -c $__c -n '__fish_use_subcommand' -a show-seat -d 'Show properties of seats or the manager'
    complete -c $__c -n '__fish_use_subcommand' -a show-session -d 'Show properties of sessions or the manager'
    complete -c $__c -n '__fish_use_subcommand' -a show-user -d 'Show properties of users or the manager'
    complete -c $__c -n '__fish_use_subcommand' -a sleep -d 'Put the machine to sleep the best way it can'
    complete -c $__c -n '__fish_use_subcommand' -a suspend -d 'Suspend the machine to memory'
    complete -c $__c -n '__fish_use_subcommand' -a suspend-then-hibernate -d 'Suspend, then hibernate after a while'
    complete -c $__c -n '__fish_use_subcommand' -a terminate-seat -d 'Terminate all sessions on one or more seats'
    complete -c $__c -n '__fish_use_subcommand' -a terminate-session -d 'Terminate one or more sessions'
    complete -c $__c -n '__fish_use_subcommand' -a terminate-user -d 'Terminate all sessions of one or more users'
    complete -c $__c -n '__fish_use_subcommand' -a unlock-session -d 'Screen unlock one or more sessions'
    complete -c $__c -n '__fish_use_subcommand' -a unlock-sessions -d 'Screen unlock all current sessions'
    complete -c $__c -n '__fish_use_subcommand' -a user-status -d 'Show user status'
    complete -c $__c -n '__fish_seen_subcommand_from seat-status show-seat terminate-seat' -a '(__comp_slinit_loginctl_names seat)'
    complete -c $__c -n '__fish_seen_subcommand_from activate kill-session lock-session session-status show-session terminate-session unlock-session' -a '(__comp_slinit_loginctl_names session)'
    complete -c $__c -n '__fish_seen_subcommand_from disable-linger enable-linger kill-user show-user terminate-user user-status' -a '(__comp_slinit_loginctl_names user)'
end
