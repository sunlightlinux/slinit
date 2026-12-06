# fish completion for slinit-delta
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-delta -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-delta
    complete -c $__c -l diff -d 'Show a diff when overridden files differ'
    complete -c $__c -s h -l help -d 'Show this help'
    complete -c $__c -l no-pager -d 'Do not pipe output into a pager'
    complete -c $__c -s t -l type -d 'Only display a selected set of override types'
    complete -c $__c -l version -d 'Show package version'
end
