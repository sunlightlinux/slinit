# fish completion for slinit-coredumpctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-coredumpctl -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-coredumpctl
    complete -c $__c -f
    complete -c $__c -s 1 -d 'show only the most recent crash'
    complete -c $__c -l debugger -d 'the debugger for debug (default $SYSTEMD_DEBUGGER, gdb)'
    complete -c $__c -s A -l debugger-arguments
    complete -c $__c -s F -l field -d 'list the values FIELD (e.g. COREDUMP_EXE) takes'
    complete -c $__c -l file -d 'read this crash record (repeatable) instead of the storage'
    complete -c $__c -s h -l help -d 'show this help'
    complete -c $__c -l json -d 'list as JSON: pretty, short or off'
    complete -c $__c -s n -d 'show at most the N most recent crashes'
    complete -c $__c -l no-legend -d 'do not print the column headers'
    complete -c $__c -s o -l output -d 'write the core to FILE'
    complete -c $__c -s q -l quiet -d 'no informational messages or permission warning'
    complete -c $__c -s r -l reverse -d 'newest first'
    complete -c $__c -s S -l since -d 'only crashes at or after TIME'
    complete -c $__c -s U -l until -d 'only crashes at or before TIME'
    complete -c $__c -l version -d 'print the version'
    complete -c $__c -n '__fish_use_subcommand' -a debug -d 'start gdb on the most recent matching core (alias: gdb)'
    complete -c $__c -n '__fish_use_subcommand' -a dump -d 'write the most recent matching core (-o FILE or stdout)'
    complete -c $__c -n '__fish_use_subcommand' -a info -d 'show details of crashes'
    complete -c $__c -n '__fish_use_subcommand' -a list -d 'list crashes (default)'
end
