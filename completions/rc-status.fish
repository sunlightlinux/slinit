# fish completion for rc-status
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-status -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in rc-status
    complete -c $__c -s a -l all -d 'Same as no args'
    complete -c $__c -s h -l help -d 'Show this help'
    complete -c $__c -s l -l list -d 'List known runlevel names'
    complete -c $__c -s r -l runlevel -d 'Print current runlevel'
    complete -c $__c -s s -l servicelist -d 'Same as no args'
    complete -c $__c -s u -l unused -d 'List services in no runlevel'
    complete -c $__c -l version -d 'Print the version'
end
