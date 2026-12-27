# fish completion for slinit-tmpfiles
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-tmpfiles -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-tmpfiles
    complete -c $__c -s E -d 'skip paths under /dev, /proc, /run and /sys'
    complete -c $__c -l boot -d 'with --create, also apply the lines marked !'
    complete -c $__c -l cat-config -d 'print the configuration files in effect and exit'
    complete -c $__c -l clean -d 'systemd-tmpfiles form: remove what is older than a lines Age below its directory'
    complete -c $__c -l create -d 'systemd-tmpfiles form: create and adjust (lines marked ! only with --boot)'
    complete -c $__c -l dirs -d 'comma-separated tmpfiles.d directories, lowest precedence first (defaults to /usr/lib+/usr/local/lib+/run+/etc/tmpfiles.d)'
    complete -c $__c -l dry-run -d 'print actions without applying them'
    complete -c $__c -l exclude-prefix -d 'skip paths under this prefix (repeatable)'
    complete -c $__c -l graceful -d 'leave out an owner that does not exist instead of failing the line'
    complete -c $__c -l inline -d 'the arguments are configuration lines'
    complete -c $__c -s n -d 'the same as --dry-run'
    complete -c $__c -l prefix -d 'only paths under this prefix (repeatable)'
    complete -c $__c -l purge -d 'systemd-tmpfiles form: remove what the lines marked $ create; needs a configuration file named'
    complete -c $__c -l remove -d 'systemd-tmpfiles form: remove (r, R) and empty D directories (lines marked ! only with --boot)'
    complete -c $__c -l replace -rF -d 'read all configuration, what is given standing in for this file'
    complete -c $__c -l tldr -d 'as --cat-config, without comments and empty lines'
    complete -c $__c -l version -d 'print the version'
end
