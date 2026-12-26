# fish completion for slinit-openrc-convert
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-openrc-convert -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-openrc-convert
    complete -c $__c -l dry-run -d 'print what would be written without touching the filesystem'
    complete -c $__c -l enable-map -d 'suggest `slinitctl enable` for scripts symlinked from /etc/runlevels/*'
    complete -c $__c -l output-dir -d 'batch mode: write one slinit file per input into DIR'
    complete -c $__c -l verbose -d 'also print conversion notes to stderr (warnings are always printed)'
    complete -c $__c -l version -d 'print the version'
    complete -c $__c -l wrapper -d 'invocation prefix for the fallback (custom start/stop) path; must run the init.d script when appended with `<script> start`'
end
