# fish completion for slinit-systemd-convert
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-systemd-convert -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-systemd-convert
    complete -c $__c -l dry-run -d 'print what would be written without touching the filesystem'
    complete -c $__c -l no-dropins -d 'convert the unit file alone, without its drop-ins'
    complete -c $__c -l output-dir -d 'batch mode: write one slinit file per input into DIR'
    complete -c $__c -l unit-dir -d 'a unit directory to search for drop-ins, highest priority first; repeatable'
    complete -c $__c -l user -d 'convert for the calling users instance (slinit -u), as systemd --user reads the unit:'
    complete -c $__c -l verbose -d 'also print conversion notes to stderr (warnings are always printed)'
    complete -c $__c -l version -d 'print the version'
end
