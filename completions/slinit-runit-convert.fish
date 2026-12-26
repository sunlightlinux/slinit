# fish completion for slinit-runit-convert
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-runit-convert -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-runit-convert
    complete -c $__c -l dry-run -d 'print what would be written without touching the filesystem'
    complete -c $__c -l enable-map -d 'check /var/service/<name> symlink and suggest `slinitctl enable` for enabled runit svcs'
    complete -c $__c -l output-dir -d 'batch mode: write one slinit file per input into DIR (default: stdout single file)'
    complete -c $__c -l verbose -d 'also print conversion notes to stderr (warnings are always printed)'
    complete -c $__c -l version -d 'print the version'
end
