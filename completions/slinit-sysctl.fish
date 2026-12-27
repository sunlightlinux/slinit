# fish completion for slinit-sysctl
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-sysctl -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-sysctl
    complete -c $__c -l cat-config -d 'print the files that would be read, then exit'
    complete -c $__c -s h -l help -d 'this help'
    complete -c $__c -l inline -d 'the arguments are configuration lines, not files'
    complete -c $__c -s p -l prefix -d 'only keys under KEY (/net/ipv4/conf/eth0); repeatable,'
    complete -c $__c -l revert
    complete -c $__c -l root -rF -d 'prefix DIR onto every hardcoded path (test seam)'
    complete -c $__c -l save -d 'write the settings of FILE... to /run/sysctl.d/NAME.conf,'
    complete -c $__c -s s -l strict -d 'every failed write is an error (- prefix included)'
    complete -c $__c -l tldr -d 'as --cat-config, without comments and empty lines'
    complete -c $__c -s v -l verbose -d 'print a summary line to stderr; log skipped writes'
    complete -c $__c -l verify -d 'read every value back; one that differs is a failed write'
    complete -c $__c -s V -l version -d 'version string'
end
