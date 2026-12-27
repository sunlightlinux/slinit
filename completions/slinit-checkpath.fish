# fish completion for slinit-checkpath
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-checkpath -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-checkpath
    complete -c $__c -s D -d 'ensure directory exists and is empty'
    complete -c $__c -s F -d 'ensure file exists and truncate'
    complete -c $__c -s W -d 'success if path is already writable'
    complete -c $__c -s d -d 'ensure directory exists'
    complete -c $__c -l directory -d 'ensure directory exists'
    complete -c $__c -l directory-truncate -d 'ensure directory exists and is empty'
    complete -c $__c -s f -d 'ensure regular file exists'
    complete -c $__c -l file -d 'ensure regular file exists'
    complete -c $__c -l file-truncate -d 'ensure file exists and truncate'
    complete -c $__c -s m -d 'mode (octal, e.g. 0755)'
    complete -c $__c -l mode -d 'mode (octal, e.g. 0755)'
    complete -c $__c -s o -d 'owner USER[:GROUP] (name or numeric)'
    complete -c $__c -l owner -d 'owner USER[:GROUP] (name or numeric)'
    complete -c $__c -s p -d 'ensure named pipe exists'
    complete -c $__c -l pipe -d 'ensure named pipe exists'
    complete -c $__c -l version -d 'print the version'
    complete -c $__c -l writable -d 'success if path is already writable'
end
