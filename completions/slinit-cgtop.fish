# fish completion for slinit-cgtop
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-cgtop -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-cgtop
    complete -c $__c -l all -d 'include cgroups with zero tasks and zero memory'
    complete -c $__c -l delay -d 'refresh interval'
    complete -c $__c -l depth -d 'max cgroup tree depth (root = 0)'
    complete -c $__c -l iterations -d 'number of refreshes (0 = infinite)'
    complete -c $__c -l once -d 'print one delta snapshot and exit (script-friendly)'
    complete -c $__c -l sort -d 'sort column: cpu | mem | tasks | path'
    complete -c $__c -l version -d 'print the version'
end
