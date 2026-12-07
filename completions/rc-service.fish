# fish completion for rc-service
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/rc-service -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

function __comp_rc_service_names
    switch $argv[1]
        case service
            set -l ctl slinitctl
            set -q SLINITCTL; and set ctl $SLINITCTL
            timeout 2 $ctl list 2>/dev/null | string replace -r '^\[.*\] ' '' | string replace -r ' \(.*' '' | string match -rv '\t'
    end
end

for __c in rc-service
    complete -c $__c -f
    complete -c $__c -s e -l exists
    complete -c $__c -s l -l list
    complete -c $__c -s r -l resolve
    complete -c $__c -n 'test (count (commandline -opc)) -eq 1' -a '(__comp_rc_service_names service)'
    complete -c $__c -n 'test (count (commandline -opc)) -eq 2' -a continue
    complete -c $__c -n 'test (count (commandline -opc)) -eq 2' -a pause
    complete -c $__c -n 'test (count (commandline -opc)) -eq 2' -a reload
    complete -c $__c -n 'test (count (commandline -opc)) -eq 2' -a restart
    complete -c $__c -n 'test (count (commandline -opc)) -eq 2' -a start
    complete -c $__c -n 'test (count (commandline -opc)) -eq 2' -a status
    complete -c $__c -n 'test (count (commandline -opc)) -eq 2' -a stop
    complete -c $__c -n 'test (count (commandline -opc)) -eq 2' -a zap
end
