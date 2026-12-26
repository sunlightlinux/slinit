# fish completion for slinit-immortal-convert
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-immortal-convert -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-immortal-convert
    complete -c $__c -l dry-run -d 'print what would be written without touching the filesystem'
    complete -c $__c -l output-dir -d 'batch mode: write one slinit file per input into DIR (default: stdout)'
    complete -c $__c -l verbose -d 'print per-service conversion notes to stderr'
    complete -c $__c -l version -d 'print the version'
end
