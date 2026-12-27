# fish completion for slinit-shutdown
# Generated from the tool's own --help (internal/completion); do not edit.
# Regenerate: UPDATE_COMPLETIONS=1 go test ./cmd/slinit-shutdown -run TestShippedCompletionsAreCurrent
# Place in ~/.config/fish/completions/ or /usr/share/fish/vendor_completions.d/

for __c in slinit-shutdown
    complete -c $__c -s f -l force -d 'minimal shutdown path: sync + reboot syscall,'
    complete -c $__c -l grace -d 'override the SIGTERM→SIGKILL grace period'
    complete -c $__c -s h -l halt -d 'halt the machine'
    complete -c $__c -l help -d 'show this help'
    complete -c $__c -s i -l interactive -d 'prompt for the short hostname before proceeding'
    complete -c $__c -s k -d 'execute kernel loaded via kexec'
    complete -c $__c -s n -l no-sync -d 'skip filesystem sync before rebooting'
    complete -c $__c -l no-wall -d 'do not broadcast the shutdown wall message'
    complete -c $__c -s d -l no-wtmp -d 'do not write a shutdown entry to utmp/wtmp'
    complete -c $__c -s p -l poweroff -d 'power down the machine (default)'
    complete -c $__c -s r -l reboot -d 'reboot the machine'
    complete -c $__c -s s -d 'soft-reboot (restart slinit with same arguments)'
    complete -c $__c -l system -d 'full cleanup path: umount, swapoff, sync, reboot'
    complete -c $__c -l use-passed-cfd -d 'use the socket fd from SLINIT_CS_FD env var'
    complete -c $__c -l version -d 'print the version, as the only argument'
    complete -c $__c -s w -l wtmp-only -d 'write only the shutdown entry to utmp/wtmp,'
end
