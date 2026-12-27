# fish completion for slinit-cat
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-cat -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-cat
    complete -c $__c -s h -l help -d 'Show this help'
    complete -c $__c -s t -l identifier -d 'Identifier of the messages (default: the'
    complete -c $__c -l level-prefix -d 'Read "<N>" level prefixes (default yes)'
    complete -c $__c -s p -l priority -d 'Level of stdout lines: emerg, alert, crit,'
    complete -c $__c -l stderr-priority -d 'Level of stderr lines (default: --priority)'
    complete -c $__c -l version -d 'Show the version'
end
