# fish completion for rc-update
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-update -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

function __comp_rc_update_names
    switch $argv[1]
        case service
            set -l ctl slinitctl
            set -q SLINITCTL; and set ctl $SLINITCTL
            timeout 2 $ctl list 2>/dev/null | string replace -r '^\[.*\] ' '' | string replace -r ' \(.*' '' | string match -rv '\t'
    end
end

for __c in rc-update
    complete -c $__c -f
    complete -c $__c -s h -l help -d 'Show this help'
    complete -c $__c -l version -d 'Print the version'
    complete -c $__c -n '__fish_use_subcommand' -a add -d 'Register service in the runlevels'
    complete -c $__c -n '__fish_use_subcommand' -a del -d 'Remove service from the runlevels'
    complete -c $__c -n '__fish_use_subcommand' -a show -d 'List services in runlevel'
    complete -c $__c -n '__fish_use_subcommand' -a update -d 'No-op (slinit has no dep cache)'
    complete -c $__c -n '__fish_seen_subcommand_from add del' -a '(__comp_rc_update_names service)'
end
