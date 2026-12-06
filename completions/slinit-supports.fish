# fish completion for slinit-supports
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-supports -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-supports
    complete -c $__c -l format -d 'Output format: text (default) | json | markdown'
    complete -c $__c -l group-by -d 'Group list output by source, category, or kind'
    complete -c $__c -s h -l help -d 'Show this help'
    complete -c $__c -l list-all -d 'List everything (directives + opcodes + options)'
    complete -c $__c -l list-directives -d 'List every directive slinits parser accepts'
    complete -c $__c -l list-opcodes -d 'List every control-protocol opcode'
    complete -c $__c -l list-options -d 'List every value valid under options:'
    complete -c $__c -l version -d 'Print version and exit'
end
