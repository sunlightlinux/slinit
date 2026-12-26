# fish completion for slinit-nspawn
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-nspawn -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-nspawn
    complete -c $__c -s E -d 'short for --setenv'
    complete -c $__c -l boot -d 'path to the container rootfs; required'
    complete -c $__c -s h -d 'show help'
    complete -c $__c -l help -d 'show help'
    complete -c $__c -l hostname -d 'container UTS hostname (default: --name)'
    complete -c $__c -l init -d 'init binary inside the container'
    complete -c $__c -l machine-dir -d 'registry directory to write into'
    complete -c $__c -l name -d 'container name (registry key + default hostname); required'
    complete -c $__c -l private-network -d 'create CLONE_NEWNET so container has an empty network stack'
    complete -c $__c -l setenv -d 'NAME[=VALUE]: set an environment variable for the containers init; NAME alone passes on the launchers (repeatable)'
    complete -c $__c -l version -d 'print the version'
end
