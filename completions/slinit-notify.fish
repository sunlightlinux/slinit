# fish completion for slinit-notify
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-notify -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-notify
    complete -c $__c -l booted -d 'exit 0 if the system runs systemd (never, under slinit)'
    complete -c $__c -l exec -d 'after the message, run the command that follows ";"'
    complete -c $__c -l fd -d 'pass descriptor N to the fd store (FDSTORE=1); repeatable'
    complete -c $__c -l fdname -d 'name for the --fd descriptors (FDNAME=)'
    complete -c $__c -l fdstore-wipe -d 'remove the stored descriptors whose names match'
    complete -c $__c -l help -d 'show this help'
    complete -c $__c -l no-block -d 'return once sent, without waiting for the manager'
    complete -c $__c -l pid -d 'the services main pid (MAINPID=); parent by default'
    complete -c $__c -l ready -d 'the service is ready (READY=1)'
    complete -c $__c -l reloading -d 'the service is reloading (RELOADING=1)'
    complete -c $__c -l status -d 'a status line (STATUS=TEXT)'
    complete -c $__c -l stopping -d 'the service is stopping (STOPPING=1)'
    complete -c $__c -l version -d 'print the version'
end
