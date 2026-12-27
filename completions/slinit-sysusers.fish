# fish completion for slinit-sysusers
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-sysusers -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-sysusers
    complete -c $__c -l cat-config -d 'print the configuration files in effect and exit'
    complete -c $__c -l dirs -d 'comma-separated sysusers.d dirs, lowest precedence first (defaults to /usr/lib+/usr/local/lib+/run+/etc/sysusers.d)'
    complete -c $__c -l dry-run -d 'print actions without executing them'
    complete -c $__c -l inline -d 'systemd-sysusers form: the arguments are configuration lines'
    complete -c $__c -s n -d 'the same as --dry-run'
    complete -c $__c -l replace -rF -d 'systemd-sysusers form: the given configuration stands in for this file'
    complete -c $__c -l root -rF -d 'operate on the system under this directory (shadow-utils get --root)'
    complete -c $__c -l tldr -d 'as --cat-config, without comments and empty lines'
    complete -c $__c -l version -d 'print the version'
end
