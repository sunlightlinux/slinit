# fish completion for slinit-hostnamectl, hostnamectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-hostnamectl -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-hostnamectl hostnamectl
    complete -c $__c -f
    complete -c $__c -l apply -d 'With tags: apply the machine-tags.d/ files'
    complete -c $__c -s h -l help -d 'Show this help'
    complete -c $__c -s j -d 'Equivalent to --json=pretty on TTY, else --json=short'
    complete -c $__c -l json -d 'Output as JSON (off|pretty|short)'
    complete -c $__c -l no-ask-password -d 'Do not prompt for password (accepted, no-op)'
    complete -c $__c -l pretty -d 'Only set, or print, the pretty hostname'
    complete -c $__c -l static -d 'Only set, or print, the static hostname'
    complete -c $__c -l transient -d 'Only set, or print, the transient hostname'
    complete -c $__c -l version -d 'Show package version'
    complete -c $__c -n '__fish_use_subcommand' -a chassis -d 'Get/set chassis type for host'
    complete -c $__c -n '__fish_use_subcommand' -a deployment -d 'Get/set deployment environment for host'
    complete -c $__c -n '__fish_use_subcommand' -a hostname -d 'Get/set system hostname'
    complete -c $__c -n '__fish_use_subcommand' -a icon-name -d 'Get/set icon name for host'
    complete -c $__c -n '__fish_use_subcommand' -a location -d 'Get/set location for host'
    complete -c $__c -n '__fish_use_subcommand' -a status -d 'Show current hostname settings'
    complete -c $__c -n '__fish_use_subcommand' -a tags -d 'Get/set machine tags (+TAG adds, -TAG removes)'
end
