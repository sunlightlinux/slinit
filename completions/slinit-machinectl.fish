# fish completion for slinit-machinectl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-machinectl -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-machinectl
    complete -c $__c -f
    complete -c $__c -l class -d 'informational class tag (container/vm/namespace/chroot)'
    complete -c $__c -l root -d 'container rootfs as visible from the host (else /proc/PID/root)'
    complete -c $__c -l service -d 'slinit service that owns this container'
    complete -c $__c -l version -d 'print the version'
    complete -c $__c -n '__fish_use_subcommand' -a list -d 'List every registered machine + liveness'
    complete -c $__c -n '__fish_use_subcommand' -a register -d 'Register a container in /run/slinit/machines/'
    complete -c $__c -n '__fish_use_subcommand' -a show -d 'Print the raw registry file for scripting'
    complete -c $__c -n '__fish_use_subcommand' -a status -d 'Show one machines fields + liveness'
    complete -c $__c -n '__fish_use_subcommand' -a unregister -d 'Remove a machines registry entry'
end
