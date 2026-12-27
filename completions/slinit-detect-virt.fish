# fish completion for slinit-detect-virt
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-detect-virt -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-detect-virt
    complete -c $__c -s r -l chroot -d 'Detect whether this is a chroot (exit status only)'
    complete -c $__c -s c -l container -d 'Only detect whether this is a container'
    complete -c $__c -l cvm -d 'Only detect whether this is a confidential VM'
    complete -c $__c -s h -l help -d 'Show this help'
    complete -c $__c -l list -d 'List the ids that can be printed'
    complete -c $__c -l list-cvm -d 'List the confidential VM ids that can be printed'
    complete -c $__c -l private-users -d 'Detect whether this is a user namespace (exit status only)'
    complete -c $__c -s q -l quiet -d 'Do not print the id'
    complete -c $__c -l version -d 'Show the version'
    complete -c $__c -s v -l vm -d 'Only detect whether this is a VM'
end
