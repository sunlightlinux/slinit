# fish completion for slinit-inhibit
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-inhibit -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-inhibit
    complete -c $__c -s h -l help -d 'Show this help'
    complete -c $__c -l json -d 'Print --list as JSON: pretty, short or off'
    complete -c $__c -l list -d 'List the active inhibitor locks'
    complete -c $__c -l mode -d 'block, block-weak or delay (default block)'
    complete -c $__c -l no-legend -d 'Do not print the header and footer of --list'
    complete -c $__c -l signal -d 'With --mode=delay, send SIGNAL to COMMAND when the'
    complete -c $__c -l version -d 'Show the version'
    complete -c $__c -l what -d 'Colon-separated list of what to inhibit: shutdown,'
    complete -c $__c -l who -d 'Who is taking the lock (default: the command line)'
    complete -c $__c -l why -d 'Why the lock is taken (default "Unknown reason")'
end
