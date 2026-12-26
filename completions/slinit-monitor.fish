# fish completion for slinit-monitor
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-monitor -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-monitor
    complete -c $__c -s c -l command -d 'Command to execute on state change'
    complete -c $__c -s E -l env -d 'Monitor environment changes instead of services'
    complete -c $__c -s e -l exit -d 'Exit after first command execution'
    complete -c $__c -s h -l help -d 'Show this help message'
    complete -c $__c -s i -l initial -d 'Execute command for initial state'
    complete -c $__c -s p -l socket-path -rF -d 'Explicit socket path'
    complete -c $__c -l str-failed -d 'Custom text for failed (default: failed)'
    complete -c $__c -l str-set -d 'Custom text for set (default: set)'
    complete -c $__c -l str-started -d 'Custom text for started (default: started)'
    complete -c $__c -l str-stopped -d 'Custom text for stopped (default: stopped)'
    complete -c $__c -l str-unset -d 'Custom text for unset (default: unset)'
    complete -c $__c -s s -l system -d 'Monitor system instance'
    complete -c $__c -s u -l user -d 'Monitor user instance'
    complete -c $__c -l version -d 'Print the version and exit'
end
