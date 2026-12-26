# fish completion for slinit-check
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-check -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

function __comp_slinit_check_names
    switch $argv[1]
        case service
            set -l ctl slinitctl
            set -q SLINITCTL; and set ctl $SLINITCTL
            timeout 2 $ctl list 2>/dev/null | string replace -r '^\[.*\] ' '' | string replace -r ' \(.*' '' | string match -rv '\t'
    end
end

for __c in slinit-check
    complete -c $__c -f
    complete -c $__c -s e -l env-file -rF -d 'Load environment variables from file'
    complete -c $__c -s h -l help -d 'Show this help message'
    complete -c $__c -s n -l online -d 'Query running daemon for service dirs and env'
    complete -c $__c -s d -l services-dir -rF -d 'Service directory to search (can be repeated)'
    complete -c $__c -s p -l socket-path -rF -d 'Socket path for online mode'
    complete -c $__c -s s -l system -d 'Use system service directories'
    complete -c $__c -s u -l user -d 'Use user service directories'
    complete -c $__c -l version -d 'Print the version and exit'
    complete -c $__c -a '(__comp_slinit_check_names service)'
end
